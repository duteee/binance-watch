package strategyx

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEventFieldNamesCannotBeShadowed(t *testing.T) {
	for _, name := range []string{"price", "eventValue"} {
		for _, group := range []string{"variables", "sources", "rankings"} {
			d := eventDefinition(Trigger{Type: TriggerTrade}, name+" > 100")
			switch group {
			case "variables":
				d.Variables = map[string]string{name: "close"}
			case "sources":
				d.Sources = map[string]MarketSource{name: {Expr: "close"}}
			case "rankings":
				d.Rankings = map[string]Ranking{name: {Expr: "close"}}
			}
			if _, err := Compile(d); err == nil || !strings.Contains(err.Error(), group+"."+name) {
				t.Fatalf("expected %s.%s conflict, got %v", group, name, err)
			}
			d.EntryRules[0].Trigger = nil
			if _, err := Compile(d); err != nil {
				t.Fatalf("legacy alias %s.%s: %v", group, name, err)
			}
		}
		d := eventDefinition(Trigger{Type: TriggerTrade}, name+" > $"+name)
		d.Params = map[string]float64{name: 100}
		compileSemantics(t, d)
	}
}

func TestReplayNeverSubstitutesZeroForMissingData(t *testing.T) {
	const prefix = `{"mode":"events","events":[{"type":"external","model":"alpha","symbol":"BTCUSDT","timeMs":1704067200123,"price":100,`
	for _, fields := range []string{
		`"features":{"score":null}`, `"features":{"score":1,"score":0}`, `"features":{"score":false}`,
		`"features":{"score":1},"features":{"score":0}`, `"Features":{"score":1}`,
		`"features":{"score":0},"volume":null`, `"features":{"score":0},"TimeMS":1704067200100`,
	} {
		var replay EventReplay
		if json.Unmarshal([]byte(prefix+fields+`}]}`), &replay) == nil {
			t.Errorf("accepted %s", fields)
		}
	}
	var replay EventReplay
	if err := json.Unmarshal([]byte(prefix+`"features":{"score":0}}]}`), &replay); err != nil {
		t.Fatal(err)
	}
	if score, ok := replay.Events[0].Features["score"]; !ok || score != 0 {
		t.Fatal("genuine zero was dropped")
	}
	for _, raw := range []string{`{"type":"trade","type":"mark"}`, `{"Type":"trade"}`, `{"type":"trade","edge":null}`} {
		var tr Trigger
		if json.Unmarshal([]byte(raw), &tr) == nil {
			t.Errorf("ambiguous trigger accepted: %s", raw)
		}
	}
}

func TestReplayChecksVolumeOnDemandAndValidatesFills(t *testing.T) {
	for _, tc := range []struct {
		expr, fields string
		bad          bool
	}{
		{"price > 100", "", false},
		{"price > 100", `,"value":5`, true},
		{"eventValue == 0", "", true},
		{"eventValue == 0", `,"volume":0`, false},
		{`volumeRatio("1m", 5) > 2`, "", true},
		{`volumeRatio("1m", 5) > 2`, `,"volume":2`, false},
	} {
		cs := compileSemantics(t, eventDefinition(Trigger{Type: TriggerTrade}, tc.expr))
		var replay EventReplay
		if err := json.Unmarshal([]byte(`{"mode":"events","events":[{"type":"trade","symbol":"BTCUSDT","price":100,"timeMs":1704067200123`+tc.fields+`}]}`), &replay); err != nil {
			t.Fatal(err)
		}
		if err := ValidateEventReplay(cs, &replay); (err != nil) != tc.bad {
			t.Errorf("%s fields %s: %v", tc.expr, tc.fields, err)
		}
	}
	def := eventDefinition(Trigger{Type: TriggerFill}, "true")
	cs := compileSemantics(t, def)
	eng := NewEngine(cs)
	st := NewState("BTCUSDT")
	zero, one := 0., 1.
	for _, qty := range []*float64{nil, &zero, &one} {
		input := MarketEvent{Type: TriggerFill, Price: 100, Symbol: st.Symbol, TimeMS: 1704067200123, Value: qty}
		err := ValidateEventReplay(cs, &EventReplay{Mode: "events", Events: []MarketEvent{input}})
		out := eng.StepEvent(st, NewEvaluator(nil, nil), -1, true, input)
		if (err == nil) != (qty == &one) || (len(out) != 0) != (qty == &one) {
			t.Fatalf("invalid fill handling %+v, %v %+v", input, err, out)
		}
	}
}

// Exercise the actual TypeScript picker with the Go metadata returned by
// /api/indicators. No second, hand-maintained list of indicator names.
func TestEditorSnippetsCompileWithEngine(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node required for editor contract")
	}
	cmd := exec.CommandContext(t.Context(), node, "--input-type=module", "-e", `
		import { readFileSync } from "node:fs";
		import { formulaGroups } from "./src/lib/formulas.ts";
		import { triggerLabels, triggerFor, initialMetric, metricExpression } from "./src/lib/eventRules.ts";
		const metas = JSON.parse(readFileSync(0, "utf8"));
		const tests = [];
		for (const threshold of [".5", "-.5", "1.", "010", "0.00000001"]) {
		  tests.push({trigger: triggerFor("trade"), code: metricExpression({...initialMetric("trade"), threshold})});
		}
		for (const type of Object.keys(triggerLabels)) {
		  const trigger = triggerFor(type);
		  const add = (code, exit = false) => tests.push({trigger, code, exit});
		  add(metricExpression(initialMetric(type)));
		  for (const [group, items] of formulaGroups({metas, scaleOutCount:1}, true, undefined, false, trigger)) {
		    if (type !== "trade" && group !== "当前触发事件") continue;
		    for (const [raw] of items) {
		      const text = raw.trim();
		      let code = text;
		      if (group === "序列") code = "last(" + text + ")";
		      if (text === "[idx-1]") code = "closeS()" + text;
		      if (text === "!") code = "!false";
		      if (["&&","||"].includes(text)) code = "true " + text + " false";
		      if ([">=","<=","==","!="].includes(text)) code = "close " + text + " open";
		      if (!/^(?:!|true |close [<>=!]|idx >=|cross|sustained|occurred|cooldown|isLong|isShort|scaledOut)/.test(code)
		        && !code.includes(" >= ")) code += " > 0";
		      add(code, group.startsWith("持仓"));
		    }
		  }
		}
		process.stdout.write(JSON.stringify(tests));
	`)
	cmd.Dir = filepath.Join("..", "..", "frontend")
	meta, err := json.Marshal(ListIndicators())
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdin = bytes.NewReader(meta)
	out, err := cmd.Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			t.Fatalf("editor failed: %s", e.Stderr)
		}
		t.Fatal(err)
	}
	var tests []struct {
		Trigger Trigger
		Code    string
		Exit    bool
	}
	if err := json.Unmarshal(out, &tests); err != nil || len(tests) < len(ListIndicators())*2 {
		t.Fatalf("invalid editor fixture (%d): %v", len(tests), err)
	}
	for _, tc := range tests {
		d := eventDefinition(tc.Trigger, tc.Code)
		if tc.Exit {
			d.EntryRules[0].WhenExpr = "true"
			d.Exits = ExitRules{Trigger: &tc.Trigger, OnSignalExpr: tc.Code, ScaleOut: []ScaleOut{{AtPct: 1, Fraction: .5}}}
		}
		if _, err := Compile(d); err != nil {
			t.Errorf("%s %q: %v", tc.Trigger.Type, tc.Code, err)
		}
	}
	t.Logf("checked %d snippets and picker defaults", len(tests))
}
