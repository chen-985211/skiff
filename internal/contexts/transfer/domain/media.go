package domain

// MediaPlan describes the ordered pieces of a public on-demand rendition.
// The first track holds video (or standalone audio); a second holds its accompanying audio.
type MediaPlan struct {
	// CaptionHeaders are the ordered EXT-X-MAP indexes. An empty list records a
	// playlist with no map; nil identifies older queues that did not save layout.
	CaptionHeaders []int `json:",omitzero"`
	// Single-track HLS can omit all stream type information.
	StreamType string          `json:",omitempty"`
	SourcePage string          `json:",omitempty"`
	Manifests  []MediaManifest `json:",omitempty"`
	Seconds    int
	Tracks     [][]string
	AudioOnly  bool
	WebVTT     bool
}

type MediaManifest struct {
	SourceVersion
	SHA256 string
}

func (t *Task) SetMedia(plan *MediaPlan, subtitleFor string) {
	t.record.PageMedia = true
	t.record.Media = plan
	t.record.SubtitleFor = subtitleFor
	t.record.PrivateVideo = t.record.DirectVideo()
}

// SubtitleTarget is the intended companion name before reserving a free output path.
func (t *Task) SetSubtitleTarget(name string) { t.record.SubtitleTarget = name }

func (t *Task) SetMediaPage(page string) { t.record.MediaPage = page }

// BindSubtitle keeps repeated downloads of one URL tied to their own movie.
func (t *Task) BindSubtitle(ownerID, suffix string) {
	t.record.SubtitleOwnerID, t.record.SubtitleSuffix = ownerID, suffix
}

func (r Record) DirectVideo() bool { return r.PageMedia && r.Media == nil && r.SubtitleFor == "" }

func (r Record) HasMediaCache() bool {
	return r.Media != nil || r.SubtitleOwnerID != "" || r.DirectVideo()
}
