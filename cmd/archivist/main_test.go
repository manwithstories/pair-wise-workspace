package main

import (
	"testing"

	"archivist/internal/demo"
)

func TestParseArgsValidation(t *testing.T) {
	if _, err := parseArgs([]string{"--seed", "x", "--fault-set", "normal"}); err == nil {
		t.Fatal("bad seed rejected")
	}
	if _, err := parseArgs([]string{"--fault-set", "normal", "--frames", "0"}); err == nil {
		t.Fatal("zero frames rejected")
	}
	if _, err := parseArgs([]string{"--fault-set", "normal", "--rates", "9"}); err == nil {
		t.Fatal("rates out of range rejected")
	}
	o, err := parseArgs([]string{"--seed", "17", "--frames", "12", "--rates", "2",
		"--fault-set", "normal,corrupt", "--repeat", "3"})
	if err != nil {
		t.Fatal(err)
	}
	if o.seed != 17 || o.frames != 12 || o.rates != 2 || o.repeat != 3 || len(o.faultSets) != 2 {
		t.Fatalf("parsed options wrong: %+v", o)
	}
}

func TestBuildConfigAndProxies(t *testing.T) {
	cfg := buildConfig(3)
	if len(cfg.Tracks[0].Renditions) != 3 {
		t.Fatalf("rends = %v", cfg.Tracks[0].Renditions)
	}
	if len(buildProxies(1)) != 0 {
		t.Fatal("rates=1 must request no derived proxies")
	}
	if len(buildProxies(3)) != 2 {
		t.Fatal("rates=3 must request two proxies")
	}
}

func TestRunDemoAcceptanceSmall(t *testing.T) {
	code := runDemo(options{
		seed: 17, frames: 24, rates: 2, repeat: 2,
		faultSets: []demo.FaultSet{
			demo.FaultNormal, demo.FaultTruncated, demo.FaultCorrupt,
			demo.FaultMissingIndex, demo.FaultOverBudget,
		},
	})
	if code != ExitOK {
		t.Fatalf("demo exit = %d, want 0", code)
	}
}
