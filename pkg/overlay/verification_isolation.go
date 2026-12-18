package overlay

// Dependencies precede their consumers, so one pass also blocks indirect consumers.
func filterStagedWorkers(ordered []stagedWorker, excluded map[string]bool) (kept []stagedWorker, blocked []string) {
	for _, w := range ordered {
		if excluded[w.workerID] {
			continue
		}
		for _, dep := range w.dependsOn {
			if excluded[dep] {
				excluded[w.workerID] = true
				blocked = append(blocked, w.workerID)
				break
			}
		}
		if !excluded[w.workerID] {
			kept = append(kept, w)
		}
	}
	return kept, blocked
}

// The full batch has already failed. Search prefixes so every probe includes
// its prerequisites. On success the last passing probe is exactly the result.
func isolateVerificationFailures(ordered []stagedWorker, check func([]stagedWorker) (bool, error)) (passing []stagedWorker, culprits, blocked []string, err error) {
	for len(ordered) > 0 {
		lo, hi := 0, len(ordered)
		for hi-lo > 1 {
			mid := (lo + hi) / 2
			ok, err := check(ordered[:mid])
			if err != nil {
				return nil, culprits, blocked, err
			}
			if ok {
				lo = mid
			} else {
				hi = mid
			}
		}
		id := ordered[lo].workerID
		culprits = append(culprits, id)
		next, deps := filterStagedWorkers(ordered, map[string]bool{id: true})
		blocked = append(blocked, deps...)
		if len(next) == lo {
			return next, culprits, blocked, nil
		}
		ok, err := check(next)
		if err != nil {
			return nil, culprits, blocked, err
		}
		if ok {
			return next, culprits, blocked, nil
		}
		ordered = next
	}
	return nil, culprits, blocked, nil
}
