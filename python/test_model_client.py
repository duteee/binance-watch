import json
import math
import threading
import unittest
from unittest.mock import Mock, patch
from http.server import BaseHTTPRequestHandler, HTTPServer

from model_client import ModelClient, ModelError, validate_values
from model_example import connect, events, observe, predict, synthetic


class ModelTests(unittest.TestCase):
    token = "btm_" + "A" * 52

    def test_validation(self):
        for url in (
            "http://192.0.2.1:8080", "http://127.0.0.1.example.com",
            "https://user:secret@example.com", "https://example.com/api",
            "https://example.com?token=abc", "ftp://127.0.0.1",
        ):
            with self.subTest(url=url), self.assertRaises(ValueError):
                ModelClient(url, self.token)
        with self.assertRaises(ValueError):
            ModelClient("http://127.0.0.1:8080", "controller")
        client = ModelClient("https://example.com", self.token)
        self.assertNotIn(self.token, repr(client))
        for bad in (
            {}, {"x": True}, {"x": None}, {"x": math.nan}, {"x": math.inf}, {"x": 10**400},
            {"bad.key": 1}, {"x" * 33: 1}, {f"x{i}": i for i in range(33)},
        ):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                validate_values(bad)
        with self.assertRaises(ValueError):
            client.submit(False, {"score": 1})
        with self.assertRaises(ValueError):
            client.submit(2**63, {"score": 1})
        with patch("http.client.HTTPSConnection") as transport:
            with self.assertRaisesRegex(ValueError, "8192"):
                client.submit(1234, {f"x{i}": 10**300 for i in range(32)})
            transport.return_value.request.assert_not_called()

    def test_market_and_publish(self):
        calls = []
        status = 200

        class Stub(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def respond(self, data):
                body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                calls.append((self.path, self.headers.get("Authorization"), body))
                self.send_response(status)
                if status == 302:
                    self.send_header("Location", "/unsafe")
                self.end_headers()
                self.wfile.write(json.dumps(data).encode())

            def do_GET(self):
                self.respond({"timestamp": 1234, "candles": synthetic()})

            def do_POST(self):
                self.respond({"ok": True, "id": "receipt"})

        with HTTPServer(("127.0.0.1", 0), Stub) as server:
            worker = threading.Thread(target=server.serve_forever, daemon=True)
            worker.start()
            try:
                client = ModelClient(f"http://127.0.0.1:{server.server_port}", self.token)
                data = client.inputs()
                values = predict(data["candles"])
                self.assertEqual(client.submit(data["timestamp"], values), "receipt")
                self.assertEqual(calls[0][0], "/api/model/input")
                self.assertEqual(calls[1][0], "/api/model/output")
                self.assertTrue(all(auth == "Bearer " + self.token for _, auth, _ in calls))
                self.assertEqual(json.loads(calls[1][2]), {"timestamp": 1234, "values": values})
                for status in (302, 503):
                    with self.assertRaises(ModelError):
                        client.submit(1234, values)
                self.assertEqual(len(calls), 4)
            finally:
                server.shutdown()
                worker.join()

    def test_replay_decision_times_and_prefixes(self):
        bars = synthetic()
        replay = events(bars)
        self.assertGreater(replay[0]["features"]["score"], 0.7)
        self.assertLess(replay[-1]["features"]["score"], 0.3)
        self.assertEqual(len({evt["id"] for evt in replay}), len(replay))
        for i, event in enumerate(replay, start=5):
            self.assertEqual(event["timeMs"], (bars[i]["ts"] + 60) * 1000)
            self.assertEqual(event["features"], predict(bars[:i + 1]))
        bars[-1]["ts"] += 60
        with self.assertRaises(ValueError):
            predict(bars)

    @patch("model_example.predict", side_effect=lambda bars: {"count": len(bars), "start": bars[0]["ts"]})
    def test_replay_uses_same_history_as_live_model(self, _):
        bars = [{"ts": 1735689600 + i * 60, "close": "100.5"} for i in range(302)]
        replay = events(bars)
        self.assertEqual(len(replay), len(bars))
        for i, event in enumerate(replay):
            history = bars[:i + 1][-300:]
            self.assertEqual(event["features"], {"count": len(history), "start": history[0]["ts"]})
            self.assertEqual(event["price"], 100.5)

    def test_replay_gap_and_malformed_inputs(self):
        bars = synthetic()
        self.assertEqual(events(bars[:5] + bars[6:]), events(bars)[-1:])
        with self.assertRaises(ValueError):
            events(bars + bars[-1:])
        with self.assertRaises(ValueError):
            events([dict(bar, ts=bar["ts"] * 1000) for bar in bars])
        with patch("model_example.predict", return_value={"score": None}), self.assertRaises(ValueError):
            events(bars)

    @patch("builtins.print")
    @patch("time.sleep")
    def test_watch_waits_for_six_consecutive_closes(self, sleep, _):
        bars = synthetic()
        data = {"model": "momentum", "symbol": "BTCUSDT", "universe": "spot",
                "timestamp": 123, "candles": bars}
        client = Mock()
        client.submit.return_value = "receipt"
        client.inputs.side_effect = [
            dict(data, candles=bars[:4]), dict(data, candles=bars[:-2] + bars[-1:]),
            data, KeyboardInterrupt,
        ]
        with self.assertRaises(KeyboardInterrupt):
            observe(client, watch=True, submit=True)
        client.submit.assert_called_once_with(123, predict(bars))
        self.assertEqual(sleep.call_count, 3)
        client.inputs.side_effect = [dict(data, candles=bars[:4])]
        with self.assertRaises(ValueError):
            observe(client, watch=False, submit=True)

    def test_interactive_token(self):
        with patch.dict("os.environ", {}, clear=True), patch("getpass.getpass", return_value=self.token) as ask:
            self.assertIsInstance(connect(), ModelClient)
            ask.assert_called_once()
        with patch.dict("os.environ", {"BT_MODEL_TOKEN": self.token}, clear=True), patch("getpass.getpass") as ask:
            self.assertIsInstance(connect(), ModelClient)
            ask.assert_not_called()

    @patch("builtins.print")
    @patch("time.sleep")
    def test_watch_is_preview_by_default(self, sleep, output):
        data = {"model": "momentum", "symbol": "BTCUSDT", "universe": "spot",
                "timestamp": 123, "candles": synthetic()[:-1]}
        update = dict(data, timestamp=124, candles=synthetic())
        client = Mock()
        for send in (False, True):
            client.inputs.side_effect = [ModelError("warmup", 503), data, data, update, KeyboardInterrupt]
            client.submit.return_value = "id"
            with self.assertRaises(KeyboardInterrupt):
                observe(client, watch=True, submit=send)
            self.assertEqual(client.submit.call_count, 2 if send else 0)
        self.assertEqual(output.call_count, 6)
        self.assertEqual(sleep.call_count, 8)
        client.inputs.side_effect = [data]
        client.submit.side_effect = ModelError("unknown", 503)
        with self.assertRaises(ModelError):
            observe(client, watch=True, submit=True)


if __name__ == "__main__":
    unittest.main()
