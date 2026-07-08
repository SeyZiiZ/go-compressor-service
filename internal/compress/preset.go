package compress

type VideoPreset struct {
	Codec    string
	CRF      int
	MaxWidth int
	Format   string
	Extra    []string // additional FFmpeg flags
	// MaxDurationSec rejects sources longer than this many seconds (0 = no cap).
	// Server-side enforcement of the product rule (guide videos are short tours);
	// client UIs pre-check but can't be trusted alone.
	MaxDurationSec int
}

type ImagePreset struct {
	Quality int
	Width   int
	Height  int
	Format  string
}

var VideoPresets = map[string]VideoPreset{
	"web-optimized": {
		Codec:          "libx264",
		CRF:            23,
		MaxWidth:       1920,
		Format:         "mp4",
		Extra:          []string{"-preset", "medium", "-movflags", "+faststart"},
		MaxDurationSec: 185, // 3 min product cap + container-rounding tolerance
	},
	"mobile": {
		Codec:          "libx264",
		CRF:            28,
		MaxWidth:       1280,
		Format:         "mp4",
		Extra:          []string{"-preset", "fast", "-movflags", "+faststart"},
		MaxDurationSec: 185,
	},
	"archive": {
		Codec:    "libx264",
		CRF:      18,
		MaxWidth: 0, // no resize
		Format:   "mp4",
		Extra:    []string{"-preset", "slow"},
	},
	"h265-efficient": {
		Codec:    "libx265",
		CRF:      28,
		MaxWidth: 1920,
		Format:   "mp4",
		Extra:    []string{"-preset", "medium", "-tag:v", "hvc1"},
	},
}

var ImagePresets = map[string]ImagePreset{
	"web-optimized": {Quality: 80, Width: 1920, Height: 0, Format: "webp"},
	"thumbnail":     {Quality: 70, Width: 320, Height: 320, Format: "jpeg"},
	"mobile":        {Quality: 75, Width: 1280, Height: 0, Format: "webp"},
	"archive":       {Quality: 95, Width: 0, Height: 0, Format: "png"},
}
