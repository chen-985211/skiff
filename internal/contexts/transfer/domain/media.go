package domain

// MediaPlan describes the ordered pieces of a public on-demand rendition.
// The first track holds video (or standalone audio); a second holds its accompanying audio.
type MediaPlan struct {
	Seconds   int
	Tracks    [][]string
	AudioOnly bool
	WebVTT    bool
}

func (t *Task) SetMedia(plan *MediaPlan) { t.record.PageMedia = true; t.record.Media = plan }
