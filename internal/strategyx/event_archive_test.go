package strategyx

import (
	"strings"
	"testing"
)

func TestDenseDayRetainsShortWindowsAndArchivedExtremes(t *testing.T) {
	const day, start = int64(86400000), int64(400<<32 - 1000)
	plan := windowPlan{ms: day, volume: true, extremes: true}
	var w eventWindow
	// 50 different milliseconds/second crosses both the old cap and a
	// uint32 time rollover. The two extreme trades share one old bucket.
	for i := int64(0); i <= day; i += 20 {
		price := 100.0
		switch i {
		case 0:
			price = 80
		case 20:
			price = 1234
		case 40:
			price = 1
		case day - 1000:
			price = 110
		case day:
			price = 120
		}
		w.push(MarketEvent{TimeMS: start + i, Price: price, Volume: 1}, plan)
	}
	if w.size != maxEventPoints || w.archive.size < 2 || w.archive.size > 2*archiveSpans+2 || !strings.Contains(w.warning, "479") {
		t.Fatalf("hot=%d archive=%d warning=%q", w.size, w.archive.size, w.warning)
	}
	check := func(name string, duration int64, n int, want float64) {
		t.Helper()
		if got, err := w.read(name, duration, n); err != nil || got != want {
			t.Fatalf("%s(%d,%d): got %v (%v), want %v", name, duration, n, got, err, want)
		}
	}
	check("changePct", day, 0, 50)
	check("lowest", day, 0, 1)
	check("highest", day, 0, 1234)
	check("volumeRatio", day/2, 1, 1)
	check("changePct", 1000, 0, eventChangePct(120, 110))
	check("highest", 3600000, 0, 120)
	check("lowest", 3600000, 0, 100)
	check("volumeRatio", 1000, 1, 1)
	// An old price at +480ms must not leak into a boundary at +479ms.
	// A scale increase while earlier prefixes are archived affects both tiers.
	w.push(MarketEvent{TimeMS: start + day + 479, Price: 120, Volume: 0.5}, plan)
	check("changePct", day, 0, 50)
	check("volumeRatio", day/2, 1, (2160000.5-23)/(2160000+23))
	w.push(MarketEvent{TimeMS: start + day + 480, Price: 120}, plan)
	check("changePct", day, 0, 20)
	check("highest", day, 0, 120)
	check("lowest", day, 0, 100)
	w.push(MarketEvent{TimeMS: start + 2*day + 480, Price: 180}, plan)
	if w.archive.size != 0 || w.warning != "" {
		t.Fatal("expired archive survived a sparse interval")
	}
	check("changePct", day, 0, 50)
}

func TestArchiveBoundariesAndStreamReset(t *testing.T) {
	const day, start = int64(86400000), int64(1704067200000)
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, `changePct("24h") == 20 && volumeRatio("12h", 1) == 11`)
	e, st, ev := eventEngine(t, d), NewState("A"), NewEvaluator(nil, nil)
	tick := func(ms int64, vol float64) []Event {
		price := 120.0
		if ms == 0 {
			price = 100
		}
		return e.StepEvent(st, ev, -1, true, MarketEvent{Type: TriggerTrade, TimeMS: start + ms, Price: price, Volume: vol})
	}
	for _, sample := range []struct {
		ms int64
		v  float64
	}{{0, 100}, {1000, .1}, {day/2 - 10, .1}, {day/2 + 10, .2}, {day/2 + 20, .9}, {day/2 + 30, .1}, {day - 10, 0}} {
		tick(sample.ms, sample.v)
	}
	stream := st.streams[eventKey{kind: TriggerTrade}]
	// Force the middle cut into the archive as well as the initial price.
	for stream.window.size > 1 {
		stream.window.archiveFirst(stream.plan)
	}
	ev.ClearWarnings()
	if got := tick(day, 1); len(got) != 1 || !strings.Contains(strings.Join(ev.Warnings(), " "), "479") {
		t.Fatalf("archived volume split: %+v %v", got, ev.Warnings())
	}
	st.ResetEventStream(TriggerTrade)
	ev.ClearWarnings()
	if got := tick(day+1, 1); len(got) != 0 || stream.window.archive.size != 0 || stream.window.warning != "" {
		t.Fatalf("reused pre-disconnect history: %+v", got)
	}
}

func TestArchiveCannotBorrowPriceBeforeRejoin(t *testing.T) {
	const day, start = int64(86400000), int64(1704067200000)
	e := eventEngine(t, eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, `changePct("24h") >= 0`))
	st, ev := NewState("A"), NewEvaluator(nil, nil)
	tick := func(ms int64) []Event {
		return e.StepEvent(st, ev, -1, true, MarketEvent{Type: TriggerTrade, Price: 100, TimeMS: start + ms})
	}
	tick(0)
	st.RestartEntryObservation()
	tick(10)
	tick(20)
	tick(30)
	stream := st.streams[eventKey{kind: TriggerTrade}]
	for stream.window.size > 1 {
		stream.window.archiveFirst(stream.plan)
	}
	if got := tick(day + 10); len(got) != 0 {
		t.Fatalf("used an archived quote before the rule rejoined: %+v", got)
	}
	if got := tick(day + 20); len(got) != 1 {
		t.Fatalf("did not warm up with a valid retained boundary: %+v", got)
	}
}

func TestEventPagesPreserveDistantPredecessor(t *testing.T) {
	const now = int64(400<<32 + 10)
	var w eventWindow
	for _, ms := range []int64{1, now - 20, now, now + 960} {
		w.push(MarketEvent{TimeMS: ms, Price: 100}, windowPlan{ms: 1000})
	}
	for i, want := range []int64{1, now - 20, now, now + 960} {
		if got := w.point(i).ms; got != want {
			t.Fatalf("retained point %d: want %d, got %d", i, want, got)
		}
	}
	w.push(MarketEvent{TimeMS: now + 980, Price: 100}, windowPlan{ms: 1000})
	if got := w.point(0).ms; got != now-20 {
		t.Fatal(got)
	}
}

// Run with -bench=EventArchiveDenseDay -benchtime=1x for the maximum
// distinct millisecond rate. Keep this workload out of ordinary race tests.
func BenchmarkEventArchiveDenseDay(b *testing.B) {
	const day = int64(86400000)
	plan := windowPlan{ms: day, volume: true, extremes: true}
	for b.Loop() {
		var w eventWindow
		for i := int64(1); i <= day+1; i++ {
			w.push(MarketEvent{TimeMS: i, Price: 100 + float64(i%5), Volume: 1}, plan)
		}
		if w.archive.size > 2*archiveSpans+2 || w.size != maxEventPoints {
			b.Fatalf("hot=%d archive=%d", w.size, w.archive.size)
		}
		for _, tc := range []struct {
			name string
			n    int
			want float64
		}{{"changePct", 0, 0}, {"volumeRatio", 1, 1}, {"highest", 0, 104}, {"lowest", 0, 100}} {
			if got, err := w.read(tc.name, day/int64(tc.n+1), tc.n); err != nil || got != tc.want {
				b.Fatalf("%s got=%v err=%v", tc.name, got, err)
			}
		}
		b.ReportMetric(float64(w.archive.size), "archived-samples")
		b.ReportMetric(float64(w.size), "recent-samples")
	}
}
