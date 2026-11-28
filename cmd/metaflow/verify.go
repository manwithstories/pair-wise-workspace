package main

import (
	"flag"
	"fmt"
	"io"
	"math/rand"
	"os"
	"time"

	"metaflow/internal/index"
	"metaflow/internal/model"
	"metaflow/internal/provenance"
)

// cmdVerify recomputes both sides' output digests independently of any
// checkpoint, compares them, and runs randomized time queries on the left
// index to prove random access agrees with a full scan.
func cmdVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	left := fs.String("left", "", "first work directory")
	right := fs.String("right", "", "second work directory")
	queries := fs.Int("queries", 64, "random time queries per side")
	if err := fs.Parse(args); err != nil || *left == "" || *right == "" {
		fmt.Fprintln(os.Stderr, "verify: --left and --right are required")
		return exitUsage
	}
	lh, err := dirDigest(*left)
	if err != nil {
		return fail(err, exitInvalid)
	}
	rh, err := dirDigest(*right)
	if err != nil {
		return fail(err, exitInvalid)
	}
	ln, rn, err := counts(*left, *right)
	if err != nil {
		return fail(err, exitInvalid)
	}
	match := lh == rh
	if err := randomQueries(*left, *queries); err != nil {
		return fail(err, exitInvalid)
	}
	fmt.Printf("left_events=%d right_events=%d left_sha256=%s right_sha256=%s sha256_match=%t queries=%d\n",
		ln, rn, lh, rh, match && ln == rn, *queries)
	if !match || ln != rn {
		return fail(model.NewError(0, model.StageVerify, model.CodeQueryMismatch,
			"output digests differ"), exitInvalid)
	}
	return exitOK
}

// dirDigest recomputes output_sha256 from the committed index bytes.
func dirDigest(dir string) (string, error) {
	if _, err := index.ReadEntries(dir); err != nil {
		return "", model.WrapError(0, model.StageVerify, model.CodeInvalidIndex, "read entries", err)
	}
	return provenance.OutputDigest(dir)
}

func counts(left, right string) (int, int, error) {
	lr, err := index.Open(left)
	if err != nil {
		return 0, 0, err
	}
	defer lr.Close()
	rr, err := index.Open(right)
	if err != nil {
		return 0, 0, err
	}
	defer rr.Close()
	return lr.Count(), rr.Count(), nil
}

// randomQueries checks that sparse range queries return exactly the events a
// full scan would, for pseudo-random intervals over the indexed span.
func randomQueries(dir string, n int) error {
	r, err := index.Open(dir)
	if err != nil {
		return err
	}
	defer r.Close()
	pages := r.Pages()
	if len(pages) == 0 || n <= 0 {
		return nil
	}
	lo, hi := pages[0].FirstTime, pages[len(pages)-1].LastTime
	all, err := r.Range(lo, hi)
	if err != nil {
		return err
	}
	rng := rand.New(rand.NewSource(int64(len(all)) + 73))
	for i := 0; i < n; i++ {
		from := lo + rng.Int63n(max64(hi-lo, 1))
		width := rng.Int63n(max64(hi-lo, 1))/4 + 1
		to := from + width
		got, err := r.Range(from, to)
		if err != nil {
			return err
		}
		want := 0
		for _, ev := range all {
			if ev.TimeNs >= from && ev.TimeNs <= to {
				want++
			}
		}
		if len(got) != want {
			return model.NewError(0, model.StageVerify, model.CodeQueryMismatch,
				fmt.Sprintf("query [%d,%d] returned %d, scan says %d", from, to, len(got), want))
		}
	}
	return nil
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func cmdQuery(args []string) int {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	work := fs.String("work", "", "work directory")
	at := fs.Int64("at", -1, "exact time in nanoseconds")
	from := fs.Int64("from", 0, "range start in nanoseconds")
	to := fs.Int64("to", 0, "range end in nanoseconds")
	if err := fs.Parse(args); err != nil || *work == "" {
		fmt.Fprintln(os.Stderr, "query: --work is required")
		return exitUsage
	}
	start := time.Now()
	r, err := index.Open(*work)
	if err != nil {
		return fail(err, exitInvalid)
	}
	defer r.Close()
	var evs []model.Event
	if *at >= 0 {
		evs, err = r.At(*at)
	} else {
		evs, err = r.Range(*from, *to)
	}
	if err != nil {
		return fail(err, exitInvalid)
	}
	for _, ev := range evs {
		fmt.Printf("time_ns=%d track_id=%d kind=%s seq=%d source_offset=%d source_end=%d correction_ns=%d anchor_segment=%d summary=%q\n",
			ev.TimeNs, ev.TrackID, ev.Kind, ev.Seq, ev.SourceOffset, ev.SourceEnd,
			ev.CorrectionNs, ev.AnchorSeg, ev.Summary)
	}
	fmt.Printf("matches=%d elapsed_us=%d\n", len(evs), time.Since(start).Microseconds())
	return exitOK
}
