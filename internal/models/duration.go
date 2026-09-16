package models

// totalSongDurationSQL operates on songs aliased as s. An empty collection is
// zero; a NULL or legacy nonpositive track duration makes the total unknown.
// This is a read-time projection only: legacy database values are not rewritten.
const totalSongDurationSQL = `CASE
	WHEN COUNT(s.id) = 0 THEN 0
	WHEN COUNT(s.id) = COUNT(CASE WHEN s.duration > 0 THEN 1 END) THEN SUM(s.duration)
	ELSE NULL END`

// Only queued occurrences contribute, including duplicates but excluding history.
const queuedDurationSQL = `CASE
	WHEN COUNT(CASE WHEN qe.state = 'queued' AND (s.duration IS NULL OR s.duration <= 0) THEN 1 END) > 0 THEN NULL
	ELSE COALESCE(SUM(CASE WHEN qe.state = 'queued' THEN s.duration ELSE 0 END), 0) END`
