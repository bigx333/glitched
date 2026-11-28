package claude

import "glitched/internal/api"

// Jobs is how many job handles thread's launches hold, with each stop of
// them under way counting as one.
func Jobs(thread api.ID) int {
	m := threadMark(thread)
	jobs.Lock()
	defer jobs.Unlock()
	n := 0
	for key, held := range jobs.of {
		if m.covers(key) {
			n += len(held)
		}
	}
	for key := range jobs.stopping {
		if m.covers(key) || key.covers(m) {
			n++
		}
	}
	return n
}
