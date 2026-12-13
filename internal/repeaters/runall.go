package repeaters

import "context"

// RunAll refreshes every source into the store, keeping the old rows of
// any that fail, and saves. RepeaterBook runs only with a token, and only
// for the states asked for (their terms: cache what the workflow needs).
func RunAll(ctx context.Context, s *Store, f Fetcher, rb RepeaterBook, rbStates []string) map[string]error {
	errs := map[string]error{}
	run := func(name string, fn func(context.Context) ([]Repeater, SourceInfo, error)) {
		rows, info, err := fn(ctx)
		if err != nil {
			f.logf("repeaters: %s: %v", name, err)
			errs[name] = err
			s.SetError(name, info, err)
			return
		}
		s.Replace(name, rows, info)
		f.logf("repeaters: %s: %d rows", name, len(rows))
	}
	run(SrcHearHam, f.HearHam)
	run(SrcOSM, f.OSM)
	for _, c := range Coordinators {
		run(SrcCoordinator+":"+c.Name, func(ctx context.Context) ([]Repeater, SourceInfo, error) { return f.Coordinator(ctx, c) })
	}
	run(SrcRepeaterBook, func(ctx context.Context) ([]Repeater, SourceInfo, error) {
		if rb.Token == "" {
			return nil, RepeaterBookInfo, ErrNoToken
		}
		rb.Fetcher.CacheDir, rb.Fetcher.Offline, rb.Fetcher.Log = f.CacheDir, f.Offline, f.Log
		if rb.Fetcher.MaxAge == 0 {
			rb.Fetcher.MaxAge = f.MaxAge
		}
		return rb.States(ctx, rbStates)
	})
	if err := s.Save(); err != nil {
		errs["save"] = err
	}
	return errs
}
