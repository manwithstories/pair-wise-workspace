package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/clearliu/archivectl/internal/fault"
	"github.com/clearliu/archivectl/internal/fixture"
)

func cmdFixtures(args []string, stdout io.Writer) error {
	fs := newFlagSet("fixtures", io.Discard)
	out := fs.String("out", "", "directory to write fixture sets into")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *out == "" {
		return fault.Formatf("fixtures", "--out is required")
	}
	sets, err := fixture.Generate(*out)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "fixtures written to %s\n", *out)
	for _, s := range sets {
		fmt.Fprintf(stdout, "  %-14s %s\n", filepath.Base(s.Dir), s.Description)
	}
	return nil
}

// profileSpec maps a profile name onto a delivery configuration.
type profileSpec struct {
	Name     string
	Rate     uint32
	Bits     int
	Channels int
	Layout   string
}

var profiles = map[string]profileSpec{
	"pcm48-24-4": {Name: "pcm48-24-4", Rate: 48000, Bits: 24, Channels: 4, Layout: "quad"},
	"pcm48-16-2": {Name: "pcm48-16-2", Rate: 48000, Bits: 16, Channels: 2, Layout: "stereo"},
}

func lookupProfile(name string) (profileSpec, error) {
	p, ok := profiles[name]
	if !ok {
		return profileSpec{}, fault.Formatf("cli", "unknown profile %q (want pcm48-24-4 or pcm48-16-2)", name)
	}
	return p, nil
}

// resolveManifest accepts either a manifest file path or a directory that
// contains manifest.json.
func resolveManifest(input string) (string, error) {
	st, err := os.Stat(input)
	if err != nil {
		return "", fault.Formatf("cli", "input %s: %v", input, err)
	}
	if st.IsDir() {
		p := filepath.Join(input, "manifest.json")
		if _, err := os.Stat(p); err != nil {
			return "", fault.Formatf("cli", "input directory %s has no manifest.json", input)
		}
		return p, nil
	}
	return input, nil
}
