package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"stocks/internal/shared"
	"stocks/internal/stocks"
	"stocks/internal/store"
	"stocks/internal/trading"
)

// runReplay is `server replay ...` (docs/trading.md 13 '재생'): it runs the decision records of a
// database file opened read-only again with this binary's code and prints what came out other than
// recorded. With -whatif it runs them with the configuration of this process's STOCKS_TRADING_*
// environment instead and prints the orders that change. It serves nothing, calls no upstream and
// writes nothing. A plain replay (neither -whatif nor -raw) where a record differs, leaks or cannot run
// is an error.
func runReplay(args []string, out io.Writer) error {
	f := flag.NewFlagSet("replay", flag.ContinueOnError)
	f.SetOutput(out)
	today := time.Now().In(shared.Seoul).Format(shared.DateLayout)
	path := f.String("db", envOr("STOCKS_DB", store.DefaultPath), "database file to read, opened read-only")
	id := f.Int64("id", 0, "replay the check of this decision record and report the record (instead of -from and -to)")
	from := f.String("from", today, "first Seoul date, YYYY-MM-DD")
	to := f.String("to", today, "last Seoul date, YYYY-MM-DD")
	sleeve := f.String("sleeve", "", "replay this sleeve's records only")
	book := f.String("book", string(trading.BookA), "the paper book whose records to replay: A or B")
	whatIf := f.Bool("whatif", false, "replay with the configuration of this process's STOCKS_TRADING_* environment")
	raw := f.Bool("raw", false, "replay without the recorded adjustment of new buys")
	show := f.Int("show", 20, "how many records to list")
	asJSON := f.Bool("json", false, "print JSON")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(f.Args(), " "))
	}
	if b := trading.BookID(*book); b != trading.BookA && b != trading.BookB {
		return fmt.Errorf("-book %q: want A or B", *book)
	}
	ctx := context.Background()
	src, err := sql.Open("sqlite", "file:"+*path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer src.Close()
	opt := trading.ReplayOptions{Raw: *raw}
	if *whatIf {
		watch, err := stocks.New(src, stocks.Brokers{}).StoredWatchlist(ctx)
		if err != nil {
			return fmt.Errorf("read %s: %w", *path, err)
		}
		cfg, problems := trading.ConfigFromEnv(watch)
		if trading.BookID(*book) == trading.BookB {
			// Book B's records are replayed with book B's settings of this environment.
			trial, on, more := trading.TrialFromEnv(cfg, watch)
			if !on {
				return errors.New("-whatif -book B: STOCKS_TRADING_BOOK_B is not on in this environment")
			}
			cfg, problems = trial, append(problems, more...)
		}
		for _, p := range problems {
			fmt.Fprintln(out, "warning:", p)
		}
		opt.WhatIf = &cfg
	}
	report, err := trading.NewBookLedger(src, trading.BookID(*book)).Replay(ctx, trading.ReplaySelect{ID: *id, From: *from, To: *to, Sleeve: *sleeve}, opt)
	if errors.Is(err, trading.ErrReplay) {
		return err
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", *path, err)
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		printReplay(out, report, *show)
	}
	if bad := unreplayed(report.Results); !*whatIf && !*raw && bad > 0 {
		return fmt.Errorf("%d of %d records did not replay as recorded", bad, len(report.Results))
	}
	return nil
}

// unreplayed counts the results that could not run, differ from the record or leak.
func unreplayed(results []trading.ReplayResult) int {
	n := 0
	for _, r := range results {
		if r.Error != "" || len(r.Differs) > 0 || len(r.Leaks) > 0 {
			n++
		}
	}
	return n
}

// seoulMinute formats t as a Seoul date and minute.
func seoulMinute(t time.Time) string { return t.In(shared.Seoul).Format("2006-01-02 15:04") }

func printReplay(out io.Writer, r trading.ReplayReport, show int) {
	if len(r.Results) == 0 {
		fmt.Fprintln(out, "replay: no decision records")
		return
	}
	fmt.Fprintf(out, "replay: %d records of %d checks decided %s to %s (Seoul)\n", len(r.Results), r.Checks,
		seoulMinute(r.First), seoulMinute(r.Last))
	config := func(c trading.ReplayConfig) string {
		s := fmt.Sprintf("%s (decision code %d, environment %s", short(c.Hash), c.Code, short(c.EnvHash))
		if c.Build != "" {
			s += ", build " + short(c.Build)
		}
		return s + ")"
	}
	for _, c := range r.Configs {
		fmt.Fprintf(out, "configuration %s: %d records\n", config(c), c.Records)
		if c.Code != trading.DecisionCode {
			fmt.Fprintf(out, "  decided by decision code %d, this binary's is %d: differences are expected\n", c.Code, trading.DecisionCode)
		}
	}
	if r.WhatIf != nil {
		fmt.Fprintf(out, "what-if configuration %s\n", config(*r.WhatIf))
	}
	same, differ, failed, leaky, changed := 0, 0, 0, 0, 0
	for _, res := range r.Results {
		switch {
		case res.Error != "":
			failed++
		case len(res.Differs) > 0:
			differ++
		default:
			same++
		}
		if len(res.Leaks) > 0 {
			leaky++
		}
		changed += len(res.Orders)
	}
	fmt.Fprintf(out, "same as recorded: %d · differ: %d · could not run: %d · inputs stored after the decision: %d · orders that change: %d\n",
		same, differ, failed, leaky, changed)
	var listed []trading.ReplayResult
	for _, res := range r.Results {
		if res.Error != "" || len(res.Differs) > 0 || len(res.Leaks) > 0 || len(res.Orders) > 0 {
			listed = append(listed, res)
		}
	}
	for i, res := range listed {
		if i == show {
			fmt.Fprintf(out, "… %d more\n", len(listed)-show)
			break
		}
		line := fmt.Sprintf("#%d %s %s:", res.ID, seoulMinute(res.At), res.Sleeve)
		if res.Error != "" {
			line += " could not run: " + res.Error
		}
		if len(res.Differs) > 0 {
			line += " differs " + strings.Join(res.Differs, ", ")
		}
		if len(res.Leaks) > 0 {
			line += "; stored after the decision: " + strings.Join(res.Leaks, ", ")
		}
		fmt.Fprintln(out, line)
		for _, o := range res.Orders {
			fmt.Fprintf(out, "  %s: recorded %s → replayed %s\n", o.Symbol, orderPlan(o.Recorded), orderPlan(o.Replayed))
		}
	}
}

// orderPlan formats what came of a target.
func orderPlan(p trading.OrderPlan) string {
	var parts []string
	if p.Side != "" {
		parts = append(parts, fmt.Sprintf("%s %g", p.Side, p.Quantity))
	}
	if p.Skip != "" {
		parts = append(parts, p.Skip)
	}
	if p.Outcome != "" {
		parts = append(parts, string(p.Outcome))
	}
	if len(parts) == 0 {
		return "no target"
	}
	return strings.Join(parts, " ")
}

// short is the first 8 characters of a hash or revision.
func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
