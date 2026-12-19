package api

import "github.com/srcfl/ftw/go/internal/state"

// cardFaultRow is the bell's row for a card that refuses writes, for as long
// as it does. It is no stored notification: the card may not take one.
func cardFaultRow(w state.HistoryWriterStatus) (state.NotificationEntry, bool) {
	if w.LastError == "" {
		return state.NotificationEntry{}, false
	}
	return state.NotificationEntry{
		TsMs:      w.FailingSinceMS,
		EventType: "storage_failing",
		Title:     "FTW cannot save new readings",
		Body: "The memory card does not take writes, and it may be failing. Control keeps running, and FTW keeps " +
			"the newest readings in memory to save once the card works again. Make a full backup to another disk " +
			"and replace the card if this lasts or comes back.",
		Priority: 5,
		Status:   "ongoing",
	}, true
}
