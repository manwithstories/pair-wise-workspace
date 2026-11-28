package parse

import (
	"testing"

	"mediasync/internal/model"
)

func TestParserVersionCoverage(t *testing.T) {
	kinds := []string{
		model.KindSubtitle, model.KindChapter, model.KindID3,
		model.KindEMSG, model.KindSEI,
	}
	seen := map[string]bool{}
	for _, k := range kinds {
		v := ParserVersion(k)
		if v == "" || v == "unknown/v0" {
			t.Fatalf("kind %s has no version", k)
		}
		if seen[v] {
			t.Fatalf("duplicate parser version %q", v)
		}
		seen[v] = true
	}
	if ParserVersion("nope") != "unknown/v0" {
		t.Fatal("unknown kind must map to placeholder version")
	}
}

func TestDispatch(t *testing.T) {
	data := header("MSUB", 1000)
	data = append(data, textRecord(0, 1000, "x")...)
	evs, err := Parse(model.KindSubtitle, "f", data)
	if err != nil || len(evs) != 1 {
		t.Fatalf("dispatch subtitle: %v %d", err, len(evs))
	}
	if _, err := Parse("ghost", "f", data); err == nil {
		t.Fatal("unknown kind must error")
	}
}
