package enc

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/duckautomata/ez-local-gif/internal/graph"
)

// assertArgs compares argv slices and prints an aligned diff on mismatch so
// a golden failure is readable at a glance.
func assertArgs(t *testing.T, got, want []string) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	var b strings.Builder
	n := max(len(got), len(want))
	for i := 0; i < n; i++ {
		g, w := "<missing>", "<missing>"
		if i < len(got) {
			g = fmt.Sprintf("%q", got[i])
		}
		if i < len(want) {
			w = fmt.Sprintf("%q", want[i])
		}
		mark := "  "
		if g != w {
			mark = "!!"
		}
		fmt.Fprintf(&b, "%s [%2d] got  %s\n%s      want %s\n", mark, i, g, mark, w)
	}
	t.Errorf("argv mismatch (got %d args, want %d):\n%s", len(got), len(want), b.String())
}

// testPlan is a representative trimmed, alpha-carrying plan (a 25 fps source
// trimmed to 1.5..4 s, rendered at 25 fps).
func testPlan() *graph.Plan {
	return &graph.Plan{
		InputArgs: []string{"-ss", "1.5", "-to", "4"},
		Filter:    "[0:v]fps=25,format=rgba[out]",
		OutLabel:  "[out]",
		Width:     320,
		Height:    240,
		FPS:       25,
		HasAlpha:  true,
		Duration:  2.5,
		Frames:    62,
		TrimStart: 1.5,
		TrimEnd:   4,
		Speed:     1,
		SourceFPS: 25,
	}
}

func testMaster() Master {
	return Master{Path: "/dev/shm/ezl/job1/frames.rgba", Width: 320, Height: 240, FPS: 25, Frames: 62, HasAlpha: true}
}

func TestMasterArgs(t *testing.T) {
	got := MasterArgs("/data/blobs/ab/abcd.mov", testPlan(), "/dev/shm/ezl/job1/frames.rgba")
	want := []string{
		"-ss", "1.5", "-to", "4",
		"-i", "/data/blobs/ab/abcd.mov",
		"-filter_complex", "[0:v]fps=25,format=rgba[out]",
		"-map", "[out]",
		"-an", "-sn", "-dn",
		"-f", "rawvideo", "-pix_fmt", "rgba",
		"/dev/shm/ezl/job1/frames.rgba",
	}
	assertArgs(t, got, want)
}

func TestMasterArgs_NoInputArgsAndDefaultLabel(t *testing.T) {
	p := &graph.Plan{Filter: "[0:v]format=rgba[out]"}
	got := MasterArgs("in.gif", p, "frames.rgba")
	want := []string{
		"-i", "in.gif",
		"-filter_complex", "[0:v]format=rgba[out]",
		"-map", "[out]",
		"-an", "-sn", "-dn",
		"-f", "rawvideo", "-pix_fmt", "rgba",
		"frames.rgba",
	}
	assertArgs(t, got, want)
}

func TestMasterArgs_NilPlan(t *testing.T) {
	if got := MasterArgs("a", nil, "b"); got != nil {
		t.Fatalf("nil plan: got %v, want nil", got)
	}
	if got := StillArgs("a", nil, 0, 0); got != nil {
		t.Fatalf("nil plan: got %v, want nil", got)
	}
	if got := ProxyArgs("a", nil, 0, 0, "b"); got != nil {
		t.Fatalf("nil plan: got %v, want nil", got)
	}
}

// stillFilter builds the expected still filtergraph for testPlan-like plans:
// the plan filter, then tpad (clone for pad s) + select (gte(t,thr)) and,
// when scale is non-empty, the preview scale, all ending in [outs].
func stillFilter(plan, pad, thr, scale string) string {
	f := plan + ";[out]tpad=stop_mode=clone:stop_duration=" + pad + ",select='gte(t," + thr + ")'"
	if scale != "" {
		f += "," + scale
	}
	return f + "[outs]"
}

// Preview scale stages: alpha plans use the premultiplied chain graph.emitScale
// emits, alpha-less plans a bare lanczos scale.
const (
	alphaScale480 = "format=gbrap,premultiply=inplace=1,scale=w='min(iw,480)':h=-1:flags=lanczos,unpremultiply=inplace=1,format=rgba"
	alphaScale128 = "format=gbrap,premultiply=inplace=1,scale=w='min(iw,128)':h=-1:flags=lanczos,unpremultiply=inplace=1,format=rgba"
	plainScale480 = "scale=w='min(iw,480)':h=-1:flags=lanczos"
	plainScale360 = "scale=w='min(iw,360)':h=-1:flags=lanczos"
	alphaScale360 = "format=gbrap,premultiply=inplace=1,scale=w='min(iw,360)':h=-1:flags=lanczos,unpremultiply=inplace=1,format=rgba"
	plainScale200 = "scale=w='min(iw,200)':h=-1:flags=lanczos"
)

func TestStillArgs(t *testing.T) {
	const src = "/data/blobs/ab/abcd.mov"
	const planFilter = "[0:v]fps=25,format=rgba[out]"
	stillTail := func(filter string) []string {
		return []string{
			"-i", src,
			"-frames:v", "1",
			"-filter_complex", filter,
			"-map", "[outs]",
			"-c:v", "png", "-compression_level", "1",
			"-f", "image2pipe", "pipe:1",
		}
	}
	// testPlan: 25 fps source and output, Speed 1 → one slot is 0.04 s; the
	// seek-back is max(2/25, 0.1) + 0.04 = 0.14 s, then snapped down onto the
	// slot grid TrimStart + K*0.04. "-itsoffset K*0.04" keeps the timestamps
	// absolute, so the select threshold is half a slot before the wanted
	// slot k in output time, (k-0.5)/25, and the tpad covers the (k-K) slots
	// between the seek and the wanted frame plus one second.

	tests := []struct {
		name string
		mod  func(p *graph.Plan)
		t    float64
		maxW int
		want []string
	}{
		{
			// t=1 → source 2.5 = slot 25; seek 2.36 snaps to 2.34 (slot 21, so
			// the offset is 0.84); the wanted slot is 4 after the seek:
			// threshold (25-0.5)/25 = 0.98, pad 4/25 + 1 = 1.16.
			name: "seek a little before the target on the slot grid, scaled",
			t:    1, maxW: 480,
			want: append([]string{"-ss", "2.34", "-itsoffset", "0.84"}, stillTail(stillFilter(planFilter, "1.16", "0.98", alphaScale480))...),
		},
		{
			name: "t=0 seeks to TrimStart (no offset) and selects the first slot",
			t:    0, maxW: 480,
			want: append([]string{"-ss", "1.5"}, stillTail(stillFilter(planFilter, "1", "0", alphaScale480))...),
		},
		{
			name: "negative t clamps to TrimStart",
			t:    -3, maxW: 480,
			want: append([]string{"-ss", "1.5"}, stillTail(stillFilter(planFilter, "1", "0", alphaScale480))...),
		},
		{
			// Target clamps to 3.999 (slot 62, capped at 61 — the render's fps
			// stage runs round=down, so floor(2.5*25) = 62 slots end at 61);
			// seek 3.859 snaps to 3.82 (slot 58, offset 2.32) → slot 3 after
			// the seek, threshold (61-0.5)/25 = 2.42. The frames from 3.82 on
			// exist, and tpad holds the last one if the input ends first.
			name: "t past the trim end clamps to just inside TrimEnd",
			t:    99, maxW: 480,
			want: append([]string{"-ss", "3.82", "-itsoffset", "2.32"}, stillTail(stillFilter(planFilter, "1.12", "2.42", alphaScale480))...),
		},
		{
			// Source 3.5; slots are 0.08 s of source: back 0.18 → 3.32 snaps to
			// 3.26 (slot 22, offset 1.76 source seconds); wanted slot 25 → 3
			// after the seek, threshold 0.98 output seconds.
			name: "speed 2 maps output time to source time",
			mod:  func(p *graph.Plan) { p.Speed = 2 },
			t:    1, maxW: 480,
			want: append([]string{"-ss", "3.26", "-itsoffset", "1.76"}, stillTail(stillFilter(planFilter, "1.12", "0.98", alphaScale480))...),
		},
		{
			// Source 2; slots are 0.02 s of source: back 0.12 → 1.88 (slot 19,
			// offset 0.38); wanted slot 25 → 6 after the seek.
			name: "speed 0.5 (slow motion) maps output time to source time",
			mod:  func(p *graph.Plan) { p.Speed = 0.5 },
			t:    1, maxW: 480,
			want: append([]string{"-ss", "1.88", "-itsoffset", "0.38"}, stillTail(stillFilter(planFilter, "1.24", "0.98", alphaScale480))...),
		},
		{
			name: "zero Speed counts as 1",
			mod:  func(p *graph.Plan) { p.Speed = 0 },
			t:    1, maxW: 480,
			want: append([]string{"-ss", "2.34", "-itsoffset", "0.84"}, stillTail(stillFilter(planFilter, "1.16", "0.98", alphaScale480))...),
		},
		{
			name: "maxW 0 skips the scale but keeps tpad/select and the [outs] label",
			t:    1, maxW: 0,
			want: append([]string{"-ss", "2.34", "-itsoffset", "0.84"}, stillTail(stillFilter(planFilter, "1.16", "0.98", ""))...),
		},
		{
			name: "no alpha: plain scale",
			mod:  func(p *graph.Plan) { p.HasAlpha = false },
			t:    1, maxW: 480,
			want: append([]string{"-ss", "2.34", "-itsoffset", "0.84"}, stillTail(stillFilter(planFilter, "1.16", "0.98", plainScale480))...),
		},
		{
			// TrimEnd 0 and Duration 0: nothing to clamp against, so the seek
			// follows t (12.11 → slot 302 = 12.08, which is also the offset
			// since TrimStart is 0); wanted slot 306 → threshold 12.22.
			name: "no trim, unknown duration: seek follows t unclamped",
			mod: func(p *graph.Plan) {
				p.InputArgs = nil
				p.TrimStart, p.TrimEnd, p.Duration, p.Frames = 0, 0, 0, 0
			},
			t: 12.25, maxW: 480,
			want: append([]string{"-ss", "12.08", "-itsoffset", "12.08"}, stillTail(stillFilter(planFilter, "1.16", "12.22", alphaScale480))...),
		},
		{
			// TrimEnd 0 but Duration 2.5: the source ends at 2.5, so t is clamped
			// to 2.499 (slot 62, capped at the render's last slot 61) and the
			// seek to 2.32 (slot 58).
			name: "no trim, known duration: t is clamped to just inside the source",
			mod: func(p *graph.Plan) {
				p.InputArgs = nil
				p.TrimStart, p.TrimEnd = 0, 0
			},
			t: 12.25, maxW: 480,
			want: append([]string{"-ss", "2.32", "-itsoffset", "2.32"}, stillTail(stillFilter(planFilter, "1.12", "2.42", alphaScale480))...),
		},
		{
			// Duration 4 s at 30 fps, plan at 33.333 fps (an fps op of 100/3;
			// gif no longer snaps to it, but any fractional rate exercises the
			// same arithmetic): t = Duration (the scrubber's maximum) clamps to
			// 3.999 = slot 133, capped at the render's last slot 132
			// (floor(4*33.333) = 133 slots, round=down); back is 0.1 + 1/33.333,
			// the seek snaps to slot 128 = 3.840038 s, and the wanted slot is 4
			// after it: threshold 131.5/33.333. Six-decimal seek/threshold text.
			name: "t = Duration on a CFR clip at a fractional rate seeks before the last frames",
			mod: func(p *graph.Plan) {
				p.InputArgs = nil
				p.Filter = "[0:v]fps=33.333,format=rgba[out]"
				p.TrimStart, p.TrimEnd, p.Duration, p.FPS, p.SourceFPS, p.Frames = 0, 0, 4, 33.333, 30, 133
			},
			t: 4, maxW: 480,
			want: append([]string{"-ss", "3.840038", "-itsoffset", "3.840038"},
				stillTail(stillFilter("[0:v]fps=33.333,format=rgba[out]", "1.120001", "3.945039", alphaScale480))...),
		},
		{
			// A 4 fps plan needs a whole 0.25 s slot of input after the seek
			// or the fps stage rounds it to zero frames: back = 0.1 + 0.25 →
			// seek 3.5 (slot 14); wanted slot 15 → threshold 14.5/4.
			name: "low output fps widens the seek-back by one slot",
			mod: func(p *graph.Plan) {
				p.InputArgs = nil
				p.Filter = "[0:v]fps=4,format=rgba[out]"
				p.TrimStart, p.TrimEnd, p.Duration, p.FPS, p.SourceFPS, p.Frames = 0, 0, 4, 4, 30, 16
			},
			t: 4, maxW: 480,
			want: append([]string{"-ss", "3.5", "-itsoffset", "3.5"},
				stillTail(stillFilter("[0:v]fps=4,format=rgba[out]", "1.25", "3.625", alphaScale480))...),
		},
		{
			// Unknown source rate: 0.5 s back (+ one slot) → 1.96 → slot 11 =
			// 1.94 (offset 0.44); wanted slot 25 → 14 after the seek.
			name: "unknown source fps seeks half a second back",
			mod:  func(p *graph.Plan) { p.SourceFPS = 0 },
			t:    1, maxW: 480,
			want: append([]string{"-ss", "1.94", "-itsoffset", "0.44"}, stillTail(stillFilter(planFilter, "1.56", "0.98", alphaScale480))...),
		},
		{
			// A low source rate widens the seek-back (2/5 s + one slot = 0.44):
			// 2.06 → slot 14 = 2.06 (offset 0.56); wanted slot 25 → 11 after
			// the seek.
			name: "low source fps seeks two source frames back",
			mod:  func(p *graph.Plan) { p.SourceFPS = 5 },
			t:    1, maxW: 480,
			want: append([]string{"-ss", "2.06", "-itsoffset", "0.56"}, stillTail(stillFilter(planFilter, "1.44", "0.98", alphaScale480))...),
		},
		{
			// t=0 with no trim: nothing to seek to, so -ss is omitted entirely
			// (FFmpeg 9's webp_anim demuxer returns nothing after any seek).
			name: "no trim and t=0 emits no -ss",
			mod: func(p *graph.Plan) {
				p.InputArgs = nil
				p.TrimStart, p.TrimEnd = 0, 0
			},
			t: 0, maxW: 480,
			want: stillTail(stillFilter(planFilter, "1", "0", alphaScale480)),
		},
		{
			// Source 2.0 → slot 12 (12.5 floors to 12); seek 1.86 (slot 9,
			// offset 0.36) → slot 3 after the seek, threshold 11.5/25.
			name: "non-seek input args survive, -ss/-to/-t are stripped",
			mod: func(p *graph.Plan) {
				p.InputArgs = []string{"-ss", "1.5", "-c:v", "libvpx-vp9", "-t", "2.5", "-to", "4"}
			},
			t: 0.5, maxW: 128,
			want: append([]string{"-ss", "1.86", "-itsoffset", "0.36", "-c:v", "libvpx-vp9"},
				stillTail(stillFilter(planFilter, "1.12", "0.46", alphaScale128))...),
		},
		{
			// TrimStart 0.1, no end, Duration 2.5 → source ends at 2.6; target
			// 0.3 (slot 5); 0.16 snaps to slot 1 = 0.14 (offset 0.04).
			name: "fractional trim start stays on the grid",
			mod:  func(p *graph.Plan) { p.TrimStart = 0.1; p.TrimEnd = 0; p.InputArgs = nil },
			t:    0.2, maxW: 480,
			want: append([]string{"-ss", "0.14", "-itsoffset", "0.04"}, stillTail(stillFilter(planFilter, "1.16", "0.18", alphaScale480))...),
		},
		{
			// A still image plan (no fps stage, Duration 0, one frame): no seek,
			// first frame.
			name: "still image plan: no seek, first frame",
			mod: func(p *graph.Plan) {
				p.InputArgs = nil
				p.Filter = "[0:v]format=rgba[out]"
				p.TrimStart, p.TrimEnd, p.Duration, p.FPS, p.SourceFPS, p.Frames = 0, 0, 0, 10, 0, 1
			},
			t: 0, maxW: 480,
			want: stillTail(stillFilter("[0:v]format=rgba[out]", "1", "0", alphaScale480)),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlan()
			if tc.mod != nil {
				tc.mod(p)
			}
			assertArgs(t, StillArgs(src, p, tc.t, tc.maxW), tc.want)
		})
	}
}

func TestStillArgsFromStart(t *testing.T) {
	const src = "/data/blobs/ab/abcd.gif"
	stillTail := func(filter string) []string {
		return []string{
			"-i", src,
			"-frames:v", "1",
			"-filter_complex", filter,
			"-map", "[outs]",
			"-c:v", "png", "-compression_level", "1",
			"-f", "image2pipe", "pipe:1",
		}
	}
	const planFilter = "[0:v]fps=25,format=rgba[out]"

	t.Run("trimmed plan seeks to TrimStart only", func(t *testing.T) {
		// t=1 → slot 25 counted from TrimStart: threshold 24.5/25 = 0.98,
		// pad 25/25 + 1 = 2.
		got := StillArgsFromStart(src, testPlan(), 1, 480)
		want := append([]string{"-ss", "1.5"}, stillTail(stillFilter(planFilter, "2", "0.98", alphaScale480))...)
		assertArgs(t, got, want)
	})

	t.Run("untrimmed plan decodes from the start without -ss", func(t *testing.T) {
		// A 3 s VFR GIF (10 x 0.1 s frames + a 2 s hold) at 10 fps: t=2.5 lies
		// in the hold; slot 25 → threshold 2.45, pad 3.5. The fps stage carries
		// the held frame to that slot, which the seeking StillArgs cannot.
		p := testPlan()
		p.InputArgs = nil
		p.Filter = "[0:v]fps=10,format=rgba[out]"
		p.TrimStart, p.TrimEnd, p.Duration, p.FPS, p.SourceFPS, p.Frames = 0, 0, 3, 10, 100.0/27, 30
		got := StillArgsFromStart(src, p, 2.5, 480)
		want := stillTail(stillFilter("[0:v]fps=10,format=rgba[out]", "3.5", "2.45", alphaScale480))
		assertArgs(t, got, want)
	})

	t.Run("t beyond the duration still clamps", func(t *testing.T) {
		// Duration 2.5 → 2.499 → slot 62, capped at the render's last slot 61
		// (round=down): threshold 60.5/25 = 2.42, pad 61/25 + 1 = 3.44.
		p := testPlan()
		p.InputArgs = nil
		p.TrimStart, p.TrimEnd = 0, 0
		got := StillArgsFromStart(src, p, 99, 0)
		want := stillTail(stillFilter(planFilter, "3.44", "2.42", ""))
		assertArgs(t, got, want)
	})

	t.Run("unknown length huge t caps the slot at maxStillIndex", func(t *testing.T) {
		// No TrimEnd/Duration/Frames: nothing clamps t, so the slot cap
		// (1<<20, as for reversed stills) has to bound the tpad/select work:
		// threshold (2^20 - 0.5)/25 = 41943.02, pad 2^20/25 + 1 = 41944.04.
		p := testPlan()
		p.InputArgs = nil
		p.TrimStart, p.TrimEnd, p.Duration, p.Frames = 0, 0, 0, 0
		got := StillArgsFromStart(src, p, 1e9, 0)
		want := stillTail(stillFilter(planFilter, "41944.04", "41943.02", ""))
		assertArgs(t, got, want)
	})

	t.Run("nil plan", func(t *testing.T) {
		if got := StillArgsFromStart(src, nil, 1, 480); got != nil {
			t.Fatalf("nil plan: got %v, want nil", got)
		}
	})
}

// TestStillSeekInvariants checks the seek geometry that keeps the still from
// ever asking ffmpeg for a frame that cannot exist: the seek is never after
// the target, never before TrimStart, at least the seek-back plus one slot
// before the target unless TrimStart intervenes, on the slot grid, the
// -itsoffset restores absolute time, and the select threshold/pad cover the
// wanted slot.
func TestStillSeekInvariants(t *testing.T) {
	plans := []struct {
		name string
		p    graph.Plan
	}{
		{"cfr 30 → fractional 33.333 fps, 4 s", graph.Plan{FPS: 33.333, SourceFPS: 30, Duration: 4, Speed: 1}},
		{"cfr 29.97 → gif 29.97 (unsnapped), 10 s", graph.Plan{FPS: 29.97, SourceFPS: 30000.0 / 1001, Duration: 10, Speed: 1}},
		{"trim 1.5..4, speed 2, 25 fps", graph.Plan{FPS: 25, SourceFPS: 25, Duration: 1.25, TrimStart: 1.5, TrimEnd: 4, Speed: 2}},
		{"slow motion 0.25, 29.97 source, 10 fps", graph.Plan{FPS: 10, SourceFPS: 29.97, Duration: 40, Speed: 0.25}},
		{"unknown source fps and duration", graph.Plan{FPS: 15, Speed: 1}},
		{"low fps 2, source 5", graph.Plan{FPS: 2, SourceFPS: 5, Duration: 10, Speed: 1}},
		// A plan that knows its frame count caps at Frames-1, which can be
		// below floor(Duration*FPS)-1: 7 sequence frames at speed 2 resampled
		// to 20 fps are 6 master frames, not 7.
		{"sequence 7 frames, speed 2, 20 fps: 6 frames", graph.Plan{FPS: 20, SourceFPS: 10, Duration: 0.35, Frames: 6, Speed: 2}},
		{"sequence 34 frames at 33 ms", graph.Plan{FPS: 30.303, SourceFPS: 30.303, Duration: 34 / 30.303, Frames: 34, Speed: 1}},
	}
	for _, pl := range plans {
		t.Run(pl.name, func(t *testing.T) {
			p := pl.p
			speed := p.Speed
			period := speed / p.FPS
			for _, tt := range []float64{0, 0.001, 0.02, 0.5, 1, 1.234, 2.499, 2.5, 3.9, 3.999, 4, 10, 39.99, 40, 99} {
				s := stillSeekFor(&p, tt, false)
				trimStart := p.TrimStart
				target := trimStart + tt*speed
				srcEnd := p.TrimEnd
				if srcEnd == 0 && p.Duration > 0 {
					srcEnd = trimStart + p.Duration*speed
				}
				if srcEnd > 0 {
					target = math.Min(target, srcEnd-stillEndMargin)
				}
				if s.start < trimStart-1e-9 {
					t.Errorf("t=%v: start %v before TrimStart %v", tt, s.start, trimStart)
				}
				if s.start > target+1e-9 {
					t.Errorf("t=%v: start %v after target %v", tt, s.start, target)
				}
				back := stillUnknownFPSSeekBack
				if p.SourceFPS > 0 {
					back = math.Max(2/p.SourceFPS, stillMinSeekBack)
				}
				if s.start > trimStart+1e-9 && target-s.start < back+period-1e-9 {
					t.Errorf("t=%v: seek-back %v shorter than %v", tt, target-s.start, back+period)
				}
				slots := (s.start - trimStart) / period
				if math.Abs(slots-math.Round(slots)) > 1e-6 {
					t.Errorf("t=%v: start %v is not on the slot grid (%v slots)", tt, s.start, slots)
				}
				// The offset undoes the seek's re-basing: it is the seek's
				// distance from TrimStart in source seconds (0 at TrimStart).
				if math.Abs(s.offset-(s.start-trimStart)) > 1e-9 || (math.Round(slots) == 0 && s.offset != 0) {
					t.Errorf("t=%v: offset %v, want start - TrimStart = %v", tt, s.offset, s.start-trimStart)
				}
				if s.reversed || s.end != 0 {
					t.Errorf("t=%v: forward plan got reversed=%v end=%v", tt, s.reversed, s.end)
				}
				// The wanted slot (in absolute output time) is between the
				// threshold and threshold + one slot, and the pad reaches it
				// from the seek. The absolute slot is capped at the render's
				// last slot: Frames-1 when the plan knows its count, else
				// floor(Duration*FPS) - 1 (the fps stage runs round=down).
				abs := math.Floor((target-trimStart)/speed*p.FPS + stillSlotEpsilon)
				durOut := p.Duration
				if durOut <= 0 && p.TrimEnd > 0 {
					durOut = (p.TrimEnd - trimStart) / speed
				}
				last := -1.0
				switch {
				case p.Frames > 0:
					last = float64(p.Frames) - 1
				case durOut > 0:
					last = math.Floor(durOut*p.FPS+stillSlotEpsilon) - 1
				}
				if last >= 0 && abs > last {
					abs = last
				}
				slotT := abs / p.FPS // absolute output time of the wanted slot
				if slotT < s.threshold-1e-9 || slotT-s.threshold > 1/p.FPS+1e-9 {
					t.Errorf("t=%v: wanted slot at %v not covered by threshold %v", tt, slotT, s.threshold)
				}
				after := max(abs-math.Round(slots), 0) / p.FPS // output seconds between the seek and the slot
				if s.pad < after+stillPadSlack-1e-9 {
					t.Errorf("t=%v: pad %v does not reach %v after the seek + slack", tt, s.pad, after)
				}
				if s.threshold < 0 || s.pad <= 0 {
					t.Errorf("t=%v: threshold %v pad %v", tt, s.threshold, s.pad)
				}
				// The from-start variant starts at TrimStart without an offset
				// and selects the same absolute slot.
				fs := stillSeekFor(&p, tt, true)
				if math.Abs(fs.start-trimStart) > 1e-9 || fs.offset != 0 {
					t.Errorf("t=%v: from-start seek %v offset %v != TrimStart %v", tt, fs.start, fs.offset, trimStart)
				}
				if math.Abs(fs.threshold-s.threshold) > 1e-9 {
					t.Errorf("t=%v: from-start threshold %v vs %v", tt, fs.threshold, s.threshold)
				}
			}
		})
	}
	// Garbage in: NaN/Inf/negative t and Speed, missing FPS never panic and
	// still give a usable seek.
	for _, tt := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -5} {
		s := stillSeekFor(&graph.Plan{Speed: math.Inf(1), TrimStart: -2}, tt, false)
		if s.start != 0 || s.offset != 0 || s.threshold != 0 || s.pad != stillPadSlack {
			t.Errorf("t=%v: got %+v", tt, s)
		}
	}
}

// TestStillSeekCapsAtPlanFrames: when the plan knows its frame count the
// still never selects a slot past Frames-1, even where floor(Duration*FPS)
// would allow one — 7 sequence frames at speed 2 resampled to 20 fps last
// 0.35 s but render 6 frames (the speed stage truncates the end timestamp),
// so t = 0.34 (slot 6 by the clock) must show slot 5, the last frame.
func TestStillSeekCapsAtPlanFrames(t *testing.T) {
	p := graph.Plan{FPS: 20, SourceFPS: 10, Duration: 0.35, Frames: 6, Speed: 2}
	// Seek-back max(2/10, 0.1) + one slot (0.1 s source) = 0.3 s before the
	// target 0.68 s → 0.38 → snapped to 3 slots = 0.3 s (the offset); slot 5
	// → threshold 4.5/20 = 0.225 in absolute time, 2 slots after the seek →
	// pad 2/20 + 1 = 1.1.
	s := stillSeekFor(&p, 0.34, false)
	if math.Abs(s.start-0.3) > 1e-9 || math.Abs(s.offset-0.3) > 1e-9 || math.Abs(s.threshold-0.225) > 1e-9 || math.Abs(s.pad-1.1) > 1e-9 {
		t.Errorf("t=0.34: got %+v, want start 0.3 offset 0.3 threshold 0.225 pad 1.1 (slot 5, the plan's last frame)", s)
	}
	// From the start: the same absolute slot 5 → the same threshold.
	if fs := stillSeekFor(&p, 0.34, true); math.Abs(fs.threshold-0.225) > 1e-9 || fs.offset != 0 {
		t.Errorf("from start: got %+v, want threshold 0.225 and no offset", fs)
	}
	// The frame-index scrubber's midpoints land on their own slots: 5.5/20
	// (target 0.55 s, seek 0.25 → 2 slots = 0.2 s) → slot 5 = 3 after the
	// seek; 4.5/20 (target 0.45, seek 0.15 → 1 slot = 0.1 s) → slot 4 = 3
	// after the seek. Thresholds 4.5/20 and 3.5/20, pad 3/20 + 1.
	if s := stillSeekFor(&p, 5.5/20, false); math.Abs(s.start-0.2) > 1e-9 || math.Abs(s.threshold-0.225) > 1e-9 || math.Abs(s.pad-1.15) > 1e-9 {
		t.Errorf("t=5.5/20: got %+v, want start 0.2 threshold 0.225 pad 1.15", s)
	}
	if s := stillSeekFor(&p, 4.5/20, false); math.Abs(s.start-0.1) > 1e-9 || math.Abs(s.threshold-0.175) > 1e-9 || math.Abs(s.pad-1.15) > 1e-9 {
		t.Errorf("t=4.5/20: got %+v, want start 0.1 threshold 0.175 pad 1.15", s)
	}
	// Without a frame count the old floor cap applies: slot 6 stays.
	p.Frames = 0
	if s := stillSeekFor(&p, 0.34, false); math.Abs(s.threshold-0.275) > 1e-9 {
		t.Errorf("no Frames: got %+v, want threshold 0.275 (slot 6)", s)
	}
}

func TestProxyArgs(t *testing.T) {
	const src = "/data/blobs/ab/abcd.mov"
	proxyTail := func(filter, pix, dur string) []string {
		return []string{
			"-i", src,
			"-filter_complex", filter,
			"-map", "[outp]",
			"-an", "-sn", "-dn",
			"-t", dur,
			"-c:v", "libwebp_anim",
			"-lossless", "0",
			"-q:v", "60",
			"-compression_level", "0",
			"-pix_fmt", pix,
			"-loop", "0",
			"-map_metadata", "-1",
			"-f", "webp",
			"proxy.webp",
		}
	}

	t.Run("defaults: 360 px, 10 s, fps capped at 15, alpha uses the premultiplied scale", func(t *testing.T) {
		got := ProxyArgs(src, testPlan(), 0, 0, "proxy.webp")
		want := append([]string{"-ss", "1.5", "-to", "4"},
			proxyTail("[0:v]fps=25,format=rgba[out];[out]fps=15,"+alphaScale360+"[outp]", "yuva420p", "10")...)
		assertArgs(t, got, want)
	})

	t.Run("explicit size/duration, low fps plan without alpha keeps the plain scale", func(t *testing.T) {
		p := testPlan()
		p.FPS = 12.5
		p.HasAlpha = false
		p.InputArgs = nil
		got := ProxyArgs(src, p, 200, 2.5, "proxy.webp")
		want := proxyTail("[0:v]fps=25,format=rgba[out];[out]"+plainScale200+"[outp]", "yuv420p", "2.5")
		assertArgs(t, got, want)
	})

	t.Run("exactly 15 fps needs no fps filter", func(t *testing.T) {
		p := testPlan()
		p.FPS = 15
		p.InputArgs = nil
		got := ProxyArgs(src, p, 0, 0, "proxy.webp")
		want := proxyTail("[0:v]fps=25,format=rgba[out];[out]"+alphaScale360+"[outp]", "yuva420p", "10")
		assertArgs(t, got, want)
	})

	t.Run("unknown plan fps still caps at 15", func(t *testing.T) {
		p := testPlan()
		p.FPS = 0
		p.InputArgs = nil
		got := ProxyArgs(src, p, 0, 0, "proxy.webp")
		want := proxyTail("[0:v]fps=25,format=rgba[out];[out]fps=15,"+alphaScale360+"[outp]", "yuva420p", "10")
		assertArgs(t, got, want)
	})

	t.Run("no alpha at 360 keeps the plain scale", func(t *testing.T) {
		p := testPlan()
		p.HasAlpha = false
		p.InputArgs = nil
		got := ProxyArgs(src, p, 0, 0, "proxy.webp")
		want := proxyTail("[0:v]fps=25,format=rgba[out];[out]fps=15,"+plainScale360+"[outp]", "yuv420p", "10")
		assertArgs(t, got, want)
	})

	// A single-frame plan (a still main source; the compiler emits no fps
	// stage for it, and an animated overlay does not change its length) at a
	// plan rate above 15 fps gets no fps stage: ffmpeg's fps filter emits
	// nothing for one frame and libwebp_anim then fails to assemble. An
	// unknown frame count (0) is not a still and keeps the cap.
	t.Run("single-frame plan at 25 fps gets no fps stage", func(t *testing.T) {
		p := testPlan()
		p.Filter = "[0:v]format=rgba[out]"
		p.InputArgs = nil
		p.Frames, p.Duration, p.TrimStart, p.TrimEnd, p.SourceFPS = 1, 0, 0, 0, 0
		got := ProxyArgs(src, p, 0, 0, "proxy.webp")
		want := proxyTail("[0:v]format=rgba[out];[out]"+alphaScale360+"[outp]", "yuva420p", "10")
		assertArgs(t, got, want)
	})
	t.Run("unknown frame count keeps the 15 fps cap", func(t *testing.T) {
		p := testPlan()
		p.InputArgs = nil
		p.Frames = 0
		got := ProxyArgs(src, p, 0, 0, "proxy.webp")
		want := proxyTail("[0:v]fps=25,format=rgba[out];[out]fps=15,"+alphaScale360+"[outp]", "yuva420p", "10")
		assertArgs(t, got, want)
	})
}

// longReversedPlan is testPlan played backwards over a 30 s trim (1.5..31.5
// s of a 25 fps source, 750 slots): a reversed proxy of it shows the last
// maxSeconds of the trimmed source, so only that tail needs decoding.
func longReversedPlan() *graph.Plan {
	p := testPlan()
	p.Filter = reversedFilter
	p.Reversed = true
	p.Duration, p.Frames, p.TrimEnd = 30, 750, 31.5
	p.InputArgs = []string{"-ss", "1.5", "-to", "31.5"}
	return p
}

// TestProxyArgs_ReversedTail: a reversed plan longer than the preview is
// seeked to just before the tail the preview shows — the reversed stills'
// seek for output time maxSeconds (the seek-back before the source slot
// shown at maxSeconds, snapped onto the slot grid and, for CFR sources, onto
// whole source frames after TrimStart) — keeping -to TrimEnd and the -t cap;
// everything else about the argv is unchanged. Seekable animation sources
// (gif/apng/avif, trimmed or not) get the plain grid-snapped seek. Forward
// plans, plans whose demuxer cannot seek (SeekUnsafe / FilterTrim: animated
// WebP) and short or unknown-length plans keep the plan's own input args.
func TestProxyArgs_ReversedTail(t *testing.T) {
	const src = "/data/blobs/ab/abcd.mov"
	proxyFilter := reversedFilter + ";[out]fps=15," + alphaScale360 + "[outp]"
	tail := func(dur string) []string {
		return []string{
			"-i", src,
			"-filter_complex", proxyFilter,
			"-map", "[outp]",
			"-an", "-sn", "-dn",
			"-t", dur,
			"-c:v", "libwebp_anim",
			"-lossless", "0",
			"-q:v", "60",
			"-compression_level", "0",
			"-pix_fmt", "yuva420p",
			"-loop", "0",
			"-map_metadata", "-1",
			"-f", "webp",
			"proxy.webp",
		}
	}
	tests := []struct {
		name       string
		mod        func(p *graph.Plan)
		maxSeconds float64
		lead       []string // argv before "-i"
		dur        string
	}{
		{
			// t=10 is output slot 250 → source slot 499 (middle 1.5 + 499.5*0.04
			// = 21.48 s); the 0.14 s seek-back gives 21.34 = slot 496 exactly, a
			// whole number of 25 fps source frames after TrimStart.
			name:       "30 s reversed, 10 s preview: seek to the last 10.16 s",
			maxSeconds: 10,
			lead:       []string{"-ss", "21.34", "-to", "31.5"},
			dur:        "10",
		},
		{
			name:       "default maxSeconds is 10",
			maxSeconds: 0,
			lead:       []string{"-ss", "21.34", "-to", "31.5"},
			dur:        "10",
		},
		{
			// 5 output slots are 6 source frames: slot 496 snaps down to 495.
			name:       "30 fps source at 25 fps snaps the seek to whole source frames",
			mod:        func(p *graph.Plan) { p.SourceFPS = 30 },
			maxSeconds: 10,
			lead:       []string{"-ss", "21.3", "-to", "31.5"},
			dur:        "10",
		},
		{
			// Speed 2 over 30 source seconds: 375 slots of 0.08 s; t=10 → slot
			// 250 → source slot 124 (middle 11.46), back 0.18 → 11.28 → slot 122.
			name: "speed 2",
			mod: func(p *graph.Plan) {
				p.Speed, p.Duration, p.Frames = 2, 15, 375
			},
			maxSeconds: 10,
			lead:       []string{"-ss", "11.26", "-to", "31.5"},
			dur:        "10",
		},
		{
			// t=2.5 → slot 62 → source slot 687 (middle 29.0), back 0.14 →
			// 28.86 = slot 684.
			name:       "a shorter preview seeks later",
			maxSeconds: 2.5,
			lead:       []string{"-ss", "28.86", "-to", "31.5"},
			dur:        "2.5",
		},
		{
			// No trim: the seek counts from 0 and the decode runs to the end.
			name: "untrimmed source: no -to",
			mod: func(p *graph.Plan) {
				p.InputArgs = nil
				p.TrimStart, p.TrimEnd = 0, 0
			},
			maxSeconds: 10,
			lead:       []string{"-ss", "19.84"},
			dur:        "10",
		},
		{
			// Without a frame count the last slot follows from the duration.
			name:       "unknown frame count, known duration",
			mod:        func(p *graph.Plan) { p.Frames = 0 },
			maxSeconds: 10,
			lead:       []string{"-ss", "21.34", "-to", "31.5"},
			dur:        "10",
		},
		{
			name: "decoder options survive between the seek and the input",
			mod: func(p *graph.Plan) {
				p.InputArgs = []string{"-ss", "1.5", "-c:v", "libvpx-vp9", "-to", "31.5"}
			},
			maxSeconds: 10,
			lead:       []string{"-ss", "21.34", "-to", "31.5", "-c:v", "libvpx-vp9"},
			dur:        "10",
		},
		{
			// An animation source the compiler trimmed with an input seek: the
			// plain grid-snapped seek (no source-frame alignment, which would
			// give 21.3 for this 30 fps cadence).
			name:       "trimmed animation source (SourceVFR) gets the plain seek",
			mod:        func(p *graph.Plan) { p.SourceVFR, p.SourceFPS = true, 30 },
			maxSeconds: 10,
			lead:       []string{"-ss", "21.34", "-to", "31.5"},
			dur:        "10",
		},
		{
			name: "animation source trimmed at the end only",
			mod: func(p *graph.Plan) {
				p.SourceVFR = true
				p.InputArgs = []string{"-to", "30"}
				p.TrimStart, p.TrimEnd = 0, 30
			},
			maxSeconds: 10,
			lead:       []string{"-ss", "19.84", "-to", "30"},
			dur:        "10",
		},
		{
			// An untrimmed GIF (a seekable animation source): the plain
			// grid-snapped seek from 0, no -to (source-frame alignment at this
			// 30 fps cadence would give 19.8).
			name: "untrimmed GIF (seekable SourceVFR) gets the plain seek",
			mod: func(p *graph.Plan) {
				p.SourceVFR, p.SourceFPS = true, 30
				p.InputArgs = nil
				p.TrimStart, p.TrimEnd = 0, 0
			},
			maxSeconds: 10,
			lead:       []string{"-ss", "19.84"},
			dur:        "10",
		},
		// --- unchanged argv ---
		{
			// An untrimmed animated WebP: its demuxer decodes nothing after
			// any -ss, which the plan states (SeekUnsafe without FilterTrim),
			// so the whole clip is decoded.
			name: "untrimmed animated WebP (SeekUnsafe) keeps decoding from the start",
			mod: func(p *graph.Plan) {
				p.SourceVFR, p.SeekUnsafe = true, true
				p.InputArgs = nil
				p.TrimStart, p.TrimEnd = 0, 0
			},
			maxSeconds: 10,
			lead:       nil,
			dur:        "10",
		},
		{
			// The seek-back reaches TrimStart: the plan's own seek stays.
			name:       "duration barely above the preview: unchanged",
			mod:        func(p *graph.Plan) { p.Duration, p.Frames = 10.1, 252 },
			maxSeconds: 10,
			lead:       []string{"-ss", "1.5", "-to", "31.5"},
			dur:        "10",
		},
		{
			name:       "preview longer than the clip: unchanged",
			maxSeconds: 60,
			lead:       []string{"-ss", "1.5", "-to", "31.5"},
			dur:        "60",
		},
		{
			name: "unknown length: unchanged",
			mod: func(p *graph.Plan) {
				p.InputArgs = []string{"-ss", "1.5"}
				p.Duration, p.Frames, p.TrimEnd = 0, 0, 0
			},
			maxSeconds: 10,
			lead:       []string{"-ss", "1.5"},
			dur:        "10",
		},
		{
			name:       "forward plan: unchanged",
			mod:        func(p *graph.Plan) { p.Reversed = false },
			maxSeconds: 10,
			lead:       []string{"-ss", "1.5", "-to", "31.5"},
			dur:        "10",
		},
		{
			// A filter-trimmed plan (animated WebP) cannot be seeked at all.
			name: "filter-trimmed plan: unchanged",
			mod: func(p *graph.Plan) {
				p.FilterTrim, p.SourceVFR = true, true
				p.InputArgs = nil
			},
			maxSeconds: 10,
			lead:       nil,
			dur:        "10",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := longReversedPlan()
			if tc.mod != nil {
				tc.mod(p)
			}
			filter := proxyFilter
			if !p.Reversed {
				filter = "[0:v]fps=25,format=rgba[out];[out]fps=15," + alphaScale360 + "[outp]"
				p.Filter = "[0:v]fps=25,format=rgba[out]"
			}
			got := ProxyArgs(src, p, 0, tc.maxSeconds, "proxy.webp")
			want := append(append([]string{}, tc.lead...), tail(tc.dur)...)
			want[len(tc.lead)+3] = filter
			assertArgs(t, got, want)
		})
	}

	// Extra inputs follow the (seeked) main input unchanged.
	p := longReversedPlan()
	p.ExtraInputs = []graph.ExtraInput{{Source: 1, Path: gifOv, Args: []string{"-stream_loop", "-1"}, Animated: true, Duration: 1.2, Loop: true}}
	got := ProxyArgs(src, p, 0, 10, "proxy.webp")
	want := cat([]string{"-ss", "21.34", "-to", "31.5", "-i", src, "-stream_loop", "-1", "-i", gifOv}, tail("10")[2:])
	assertArgs(t, got, want)

	// The seek is the reversed still's seek for t = maxSeconds at every
	// length, rate and speed: never after the source slot it needs, on the
	// grid, source-frame aligned for CFR sources, inside the trim.
	plans := []graph.Plan{
		{FPS: 30, SourceFPS: 30, Duration: 40, Speed: 1, Reversed: true, TrimStart: 2, TrimEnd: 42},
		{FPS: 25, SourceFPS: 30, Duration: 40, Speed: 1, Reversed: true},
		{FPS: 33.333, SourceFPS: 30, Duration: 40, Frames: 1333, Speed: 1, Reversed: true},
		{FPS: 25, SourceFPS: 25, Duration: 20, Frames: 500, TrimStart: 1.5, TrimEnd: 41.5, Speed: 2, Reversed: true},
		{FPS: 10, SourceFPS: 29.97, Duration: 40, Speed: 0.25, Reversed: true},
		{FPS: 10, SourceFPS: 10, Duration: 35, Frames: 350, TrimStart: 0.5, TrimEnd: 35.5, Speed: 1, Reversed: true, SourceVFR: true},
		{FPS: 10, SourceFPS: 10, Duration: 35, Frames: 350, Speed: 1, Reversed: true, SourceVFR: true},
		// Animated WebP, trimmed (FilterTrim) or not (SeekUnsafe alone): never.
		{FPS: 10, SourceFPS: 10, Duration: 35, Frames: 350, TrimStart: 0.5, TrimEnd: 35.5, Speed: 1, Reversed: true, SourceVFR: true, FilterTrim: true, SeekUnsafe: true},
		{FPS: 10, SourceFPS: 10, Duration: 35, Frames: 350, Speed: 1, Reversed: true, SourceVFR: true, SeekUnsafe: true},
	}
	for _, p := range plans {
		g := newStillGrid(&p)
		for _, maxSeconds := range []float64{0.5, 2.5, 10, 30, 39.99, 40, 60} {
			s, ok := proxySeekFor(&p, maxSeconds)
			if p.SeekUnsafe || p.FilterTrim {
				if ok {
					t.Errorf("%+v maxSeconds=%v: a seek-unsafe plan must not be seeked, got %+v", p, maxSeconds, s)
				}
				continue
			}
			still := reversedSeekFor(&p, maxSeconds, false)
			if p.SourceVFR {
				// The plain seek: the still decodes from TrimStart here.
				still.start = g.reversedSeekStart(p.SourceFPS, float64(still.index), false)
			}
			if ok != (still.start > g.trimStart) || (ok && (s.start != still.start || s.end != still.end)) {
				t.Errorf("%+v maxSeconds=%v: proxy seek %+v ok=%v, still seek %+v", p, maxSeconds, s, ok, still)
			}
			if !ok {
				continue
			}
			slots := (s.start - g.trimStart) / g.period
			if math.Abs(slots-math.Round(slots)) > 1e-6 {
				t.Errorf("%+v maxSeconds=%v: start %v is not on the slot grid", p, maxSeconds, s.start)
			}
			if k := g.last - math.Min(math.Floor(maxSeconds*g.fps+stillSlotEpsilon), g.last); math.Round(slots) > k {
				t.Errorf("%+v maxSeconds=%v: seek slot %v is past the source slot %v the preview ends at", p, maxSeconds, slots, k)
			}
			if !p.SourceVFR {
				if err := g.phaseError(p.SourceFPS, math.Round(slots)); err >= seekPhaseTolerance {
					t.Errorf("%+v maxSeconds=%v: %v slots are %.3g s off a whole source frame", p, maxSeconds, slots, err)
				}
			}
			if p.TrimEnd > 0 && s.start >= p.TrimEnd {
				t.Errorf("%+v maxSeconds=%v: start %v not before TrimEnd %v", p, maxSeconds, s.start, p.TrimEnd)
			}
		}
	}
}

func TestRawInputArgs(t *testing.T) {
	tests := []struct {
		name string
		m    Master
		want []string
	}{
		{
			name: "integer fps",
			m:    testMaster(),
			want: []string{"-f", "rawvideo", "-pix_fmt", "rgba", "-s", "320x240", "-r", "25", "-i", "/dev/shm/ezl/job1/frames.rgba"},
		},
		{
			name: "fractional fps keeps six decimals",
			m:    Master{Path: "frames.rgba", Width: 128, Height: 128, FPS: 100.0 / 3},
			want: []string{"-f", "rawvideo", "-pix_fmt", "rgba", "-s", "128x128", "-r", "33.333333", "-i", "frames.rgba"},
		},
		{
			name: "short decimals stay short",
			m:    Master{Path: "frames.rgba", Width: 128, Height: 128, FPS: 12.5},
			want: []string{"-f", "rawvideo", "-pix_fmt", "rgba", "-s", "128x128", "-r", "12.5", "-i", "frames.rgba"},
		},
		{
			name: "missing fps falls back to 25",
			m:    Master{Path: "frames.rgba", Width: 128, Height: 128},
			want: []string{"-f", "rawvideo", "-pix_fmt", "rgba", "-s", "128x128", "-r", "25", "-i", "frames.rgba"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertArgs(t, RawInputArgs(tc.m), tc.want)
		})
	}
}

// gifAlphaFilter is the exact DESIGN.md §4.2 filtergraph with defaults.
const gifAlphaFilter = "[0:v]split[c][a];" +
	"[a]alphaextract,lut=c0='gte(val,128)*255'[m];" +
	"color=c=0x313338:s=320x240:r=25,format=rgba[bg];" +
	"[bg][c]overlay=format=auto:shortest=1,format=rgb24[f];" +
	"[f][m]alphamerge,split=3[p1][p2][p3];" +
	"[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,palettegen=max_colors=256:reserve_transparent=1:stats_mode=diff[pal];" +
	"[p2][pal]paletteuse=dither=bayer:bayer_scale=3:diff_mode=rectangle:alpha_threshold=128[out]"

func TestGIFArgs(t *testing.T) {
	raw := []string{"-f", "rawvideo", "-pix_fmt", "rgba", "-s", "320x240", "-r", "25", "-i", "/dev/shm/ezl/job1/frames.rgba"}
	gifTail := func(filter, loop string) []string {
		return []string{"-filter_complex", filter, "-map", "[out]", "-loop", loop, "-f", "gif", "out.gif"}
	}
	// Alpha masters: full-canvas frames (ffmpeg's bounding-box crop of
	// transparent frames cuts off bottom-row pixels, see GIFArgs).
	gifAlphaTail := func(filter, loop string) []string {
		return []string{"-filter_complex", filter, "-map", "[out]", "-gifflags", "-offsetting", "-loop", loop, "-f", "gif", "out.gif"}
	}

	tests := []struct {
		name string
		m    Master
		o    GIFOptions
		want []string
	}{
		{
			name: "defaults with alpha (Discord-safe)",
			m:    testMaster(),
			o:    GIFOptions{HasAlpha: true},
			want: append(append([]string{}, raw...), gifAlphaTail(gifAlphaFilter, "0")...),
		},
		{
			// A clip that mixes fully opaque and transparent frames: no
			// inter-frame transparency either (second encode, see GIFArgs).
			name: "alpha, complete frames",
			m:    testMaster(),
			o:    GIFOptions{HasAlpha: true, CompleteFrames: true},
			want: append(append([]string{}, raw...), "-filter_complex", gifAlphaFilter, "-map", "[out]",
				"-gifflags", "-offsetting-transdiff", "-loop", "0", "-f", "gif", "out.gif"),
		},
		{
			name: "complete frames without alpha changes nothing",
			m:    testMaster(),
			o:    GIFOptions{CompleteFrames: true},
			want: append(append([]string{}, raw...), gifTail(
				"[0:v]split=3[p1][p2][p3];"+
					"[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,palettegen=max_colors=256:reserve_transparent=0:stats_mode=diff[pal];"+
					"[p2][pal]paletteuse=dither=bayer:bayer_scale=3:diff_mode=rectangle[out]", "0")...),
		},
		{
			name: "defaults without alpha",
			m:    testMaster(),
			o:    GIFOptions{},
			want: append(append([]string{}, raw...), gifTail(
				"[0:v]split=3[p1][p2][p3];"+
					"[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,palettegen=max_colors=256:reserve_transparent=0:stats_mode=diff[pal];"+
					"[p2][pal]paletteuse=dither=bayer:bayer_scale=3:diff_mode=rectangle[out]", "0")...),
		},
		{
			name: "explicit options with alpha",
			m:    testMaster(),
			o: GIFOptions{
				Colors: 128, Dither: "sierra2_4a", AlphaThreshold: 180, Matte: "#FFFFFF",
				Loop: 3, StatsMode: "full", HasAlpha: true,
			},
			want: append(append([]string{}, raw...), gifAlphaTail(
				"[0:v]split[c][a];"+
					"[a]alphaextract,lut=c0='gte(val,180)*255'[m];"+
					"color=c=0xffffff:s=320x240:r=25,format=rgba[bg];"+
					"[bg][c]overlay=format=auto:shortest=1,format=rgb24[f];"+
					"[f][m]alphamerge,split[p1][p2];"+
					"[p1]palettegen=max_colors=128:reserve_transparent=1:stats_mode=full[pal];"+
					"[p2][pal]paletteuse=dither=sierra2_4a:diff_mode=rectangle:alpha_threshold=128[out]", "3")...),
		},
		{
			name: "explicit options without alpha, floyd_steinberg, custom bayer scale ignored",
			m:    testMaster(),
			o:    GIFOptions{Colors: 64, Dither: "floyd_steinberg", BayerScale: 5, Loop: 1},
			want: append(append([]string{}, raw...), gifTail(
				"[0:v]split=3[p1][p2][p3];"+
					"[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,palettegen=max_colors=64:reserve_transparent=0:stats_mode=diff[pal];"+
					"[p2][pal]paletteuse=dither=floyd_steinberg:diff_mode=rectangle[out]", "1")...),
		},
		{
			name: "bayer with explicit scale and dither none",
			m:    testMaster(),
			o:    GIFOptions{Dither: "bayer", BayerScale: 1},
			want: append(append([]string{}, raw...), gifTail(
				"[0:v]split=3[p1][p2][p3];"+
					"[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,palettegen=max_colors=256:reserve_transparent=0:stats_mode=diff[pal];"+
					"[p2][pal]paletteuse=dither=bayer:bayer_scale=1:diff_mode=rectangle[out]", "0")...),
		},
		{
			name: "out-of-range values are clamped, bad enums fall back",
			m:    Master{Path: "/dev/shm/ezl/job1/frames.rgba", Width: 320, Height: 240, FPS: 25},
			o: GIFOptions{
				Colors: 999, Dither: "bogus", BayerScale: 9, AlphaThreshold: 300,
				Matte: "not-a-color", Loop: -5, StatsMode: "weird", HasAlpha: true,
			},
			want: append(append([]string{}, raw...), gifAlphaTail(
				"[0:v]split[c][a];"+
					"[a]alphaextract,lut=c0='gte(val,255)*255'[m];"+
					"color=c=0x313338:s=320x240:r=25,format=rgba[bg];"+
					"[bg][c]overlay=format=auto:shortest=1,format=rgb24[f];"+
					"[f][m]alphamerge,split=3[p1][p2][p3];"+
					"[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,palettegen=max_colors=256:reserve_transparent=1:stats_mode=diff[pal];"+
					"[p2][pal]paletteuse=dither=bayer:bayer_scale=5:diff_mode=rectangle:alpha_threshold=128[out]", "-1")...),
		},
		{
			// palettegen rejects max_colors=2 with reserve_transparent=1 (the
			// transparent slot needs room), so the alpha minimum is 3.
			name: "low clamps and RRGGBBAA matte: alpha keeps room for the transparent slot",
			m:    Master{Path: "/dev/shm/ezl/job1/frames.rgba", Width: 320, Height: 240, FPS: 25},
			o:    GIFOptions{Colors: 1, AlphaThreshold: -4, Matte: "AbCdEf80", Dither: "none", HasAlpha: true},
			want: append(append([]string{}, raw...), gifAlphaTail(
				"[0:v]split[c][a];"+
					"[a]alphaextract,lut=c0='gte(val,1)*255'[m];"+
					"color=c=0xabcdef:s=320x240:r=25,format=rgba[bg];"+
					"[bg][c]overlay=format=auto:shortest=1,format=rgb24[f];"+
					"[f][m]alphamerge,split=3[p1][p2][p3];"+
					"[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,palettegen=max_colors=3:reserve_transparent=1:stats_mode=diff[pal];"+
					"[p2][pal]paletteuse=dither=none:diff_mode=rectangle:alpha_threshold=128[out]", "0")...),
		},
		{
			name: "2 colors with alpha is raised to 3",
			m:    testMaster(),
			o:    GIFOptions{Colors: 2, HasAlpha: true},
			want: append(append([]string{}, raw...), gifAlphaTail(
				strings.Replace(gifAlphaFilter, "max_colors=256", "max_colors=3", 1), "0")...),
		},
		{
			name: "3 colors with alpha passes through",
			m:    testMaster(),
			o:    GIFOptions{Colors: 3, HasAlpha: true},
			want: append(append([]string{}, raw...), gifAlphaTail(
				strings.Replace(gifAlphaFilter, "max_colors=256", "max_colors=3", 1), "0")...),
		},
		{
			name: "2 colors without alpha is allowed",
			m:    testMaster(),
			o:    GIFOptions{Colors: 2},
			want: append(append([]string{}, raw...), gifTail(
				"[0:v]split=3[p1][p2][p3];"+
					"[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,palettegen=max_colors=2:reserve_transparent=0:stats_mode=diff[pal];"+
					"[p2][pal]paletteuse=dither=bayer:bayer_scale=3:diff_mode=rectangle[out]", "0")...),
		},
		{
			name: "loop count above 65535 is clamped",
			m:    testMaster(),
			o:    GIFOptions{Loop: 70000},
			want: append(append([]string{}, raw...), gifTail(
				"[0:v]split=3[p1][p2][p3];"+
					"[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,palettegen=max_colors=256:reserve_transparent=0:stats_mode=diff[pal];"+
					"[p2][pal]paletteuse=dither=bayer:bayer_scale=3:diff_mode=rectangle[out]", "65535")...),
		},
		{
			name: "fractional fps is written identically in -r and the color source",
			m:    Master{Path: "/dev/shm/ezl/job1/frames.rgba", Width: 128, Height: 128, FPS: 100.0 / 3, HasAlpha: true},
			o:    GIFOptions{HasAlpha: true},
			want: append([]string{"-f", "rawvideo", "-pix_fmt", "rgba", "-s", "128x128", "-r", "33.333333", "-i", "/dev/shm/ezl/job1/frames.rgba"},
				gifAlphaTail(strings.NewReplacer("s=320x240:r=25", "s=128x128:r=33.333333").Replace(gifAlphaFilter), "0")...),
		},
		{
			name: "NTSC fps (what a gif plan of a 29.97 source now carries) is written as 29.97",
			m:    Master{Path: "/dev/shm/ezl/job1/frames.rgba", Width: 128, Height: 128, FPS: 29.97, HasAlpha: true},
			o:    GIFOptions{HasAlpha: true},
			want: append([]string{"-f", "rawvideo", "-pix_fmt", "rgba", "-s", "128x128", "-r", "29.97", "-i", "/dev/shm/ezl/job1/frames.rgba"},
				gifAlphaTail(strings.NewReplacer("s=320x240:r=25", "s=128x128:r=29.97").Replace(gifAlphaFilter), "0")...),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertArgs(t, GIFArgs(tc.m, tc.o, "out.gif"), tc.want)
		})
	}
}

func TestGifsicleArgs(t *testing.T) {
	tests := []struct {
		name string
		o    GifsicleOptions
		want []string
	}{
		{
			name: "defaults",
			o:    GifsicleOptions{},
			want: []string{"-O2", "--careful", "--loopcount=forever", "in.gif", "-o", "out.gif"},
		},
		{
			name: "doc example",
			o:    GifsicleOptions{Lossy: 40, Colors: 128},
			want: []string{"-O2", "--careful", "--lossy=40", "--colors", "128", "--loopcount=forever", "in.gif", "-o", "out.gif"},
		},
		{
			name: "everything on, order fixed",
			o:    GifsicleOptions{Lossy: 80, Colors: 64, OptimizeLevel: 3, NoCareful: true, Unoptimize: true, Threads: 4, Dither: "o8"},
			want: []string{"-U", "-O3", "--lossy=80", "--colors", "64", "--dither=o8", "-j4", "--loopcount=forever", "in.gif", "-o", "out.gif"},
		},
		{
			name: "coalesce-only fallback rung",
			o:    GifsicleOptions{Unoptimize: true, OptimizeLevel: 1},
			want: []string{"-U", "-O1", "--careful", "--loopcount=forever", "in.gif", "-o", "out.gif"},
		},
		{
			name: "clamps: level > 3, lossy > 200, colors > 256; dither without colors is dropped",
			o:    GifsicleOptions{OptimizeLevel: 7, Lossy: 500, Colors: 1000, Dither: "o8"},
			want: []string{"-O3", "--careful", "--lossy=200", "--colors", "256", "--dither=o8", "--loopcount=forever", "in.gif", "-o", "out.gif"},
		},
		{
			name: "negative values behave like unset",
			o:    GifsicleOptions{OptimizeLevel: -1, Lossy: -3, Colors: -9, Threads: -2, Loop: -1},
			want: []string{"-O2", "--careful", "--loopcount=forever", "in.gif", "-o", "out.gif"},
		},
		{
			name: "loop N writes --loopcount=N (NETSCAPE count, plays N+1 times)",
			o:    GifsicleOptions{Loop: 3},
			want: []string{"-O2", "--careful", "--loopcount=3", "in.gif", "-o", "out.gif"},
		},
		{
			name: "loop 1 (play twice)",
			o:    GifsicleOptions{Loop: 1, Lossy: 40, Colors: 128},
			want: []string{"-O2", "--careful", "--lossy=40", "--colors", "128", "--loopcount=1", "in.gif", "-o", "out.gif"},
		},
		{
			name: "loop above 65535 is clamped",
			o:    GifsicleOptions{Loop: 100000},
			want: []string{"-O2", "--careful", "--loopcount=65535", "in.gif", "-o", "out.gif"},
		},
		{
			name: "coalesce rung: -U, --disposal=background, no -O (full-canvas disposal-2 frames)",
			o:    GifsicleOptions{Unoptimize: true, DisposeBackground: true, NoOptimize: true},
			want: []string{"-U", "--disposal=background", "--careful", "--loopcount=forever", "in.gif", "-o", "out.gif"},
		},
		{
			name: "coalesce rung with lossy and a loop count",
			o:    GifsicleOptions{Unoptimize: true, DisposeBackground: true, NoOptimize: true, Lossy: 40, Loop: 3},
			want: []string{"-U", "--disposal=background", "--careful", "--lossy=40", "--loopcount=3", "in.gif", "-o", "out.gif"},
		},
		{
			// The coalesce of an input with a transparent lead-in frame: the
			// selection follows the input it applies to.
			name: "coalesce rung, lead-in frame skipped",
			o:    GifsicleOptions{Unoptimize: true, DisposeBackground: true, NoOptimize: true, SkipFirstFrame: true, Loop: 3},
			want: []string{"-U", "--disposal=background", "--careful", "--loopcount=3", "in.gif", "#1-", "-o", "out.gif"},
		},
		{
			name: "SkipFirstFrame alone keeps the default optimiser pass",
			o:    GifsicleOptions{SkipFirstFrame: true},
			want: []string{"-O2", "--careful", "--loopcount=forever", "in.gif", "#1-", "-o", "out.gif"},
		},
		{
			name: "NoOptimize alone is a plain rewrite; OptimizeLevel is ignored",
			o:    GifsicleOptions{NoOptimize: true, OptimizeLevel: 3},
			want: []string{"--careful", "--loopcount=forever", "in.gif", "-o", "out.gif"},
		},
		{
			name: "DisposeBackground without Unoptimize comes first, before -O",
			o:    GifsicleOptions{DisposeBackground: true},
			want: []string{"--disposal=background", "-O2", "--careful", "--loopcount=forever", "in.gif", "-o", "out.gif"},
		},
		{
			name: "everything on with the new flags, order fixed",
			o:    GifsicleOptions{Unoptimize: true, DisposeBackground: true, NoOptimize: true, NoCareful: true, Lossy: 80, Colors: 64, Dither: "o8", Threads: 4, Loop: 1},
			want: []string{"-U", "--disposal=background", "--lossy=80", "--colors", "64", "--dither=o8", "-j4", "--loopcount=1", "in.gif", "-o", "out.gif"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertArgs(t, GifsicleArgs("in.gif", "out.gif", tc.o), tc.want)
		})
	}
}

func TestWebPArgs(t *testing.T) {
	raw := []string{"-f", "rawvideo", "-pix_fmt", "rgba", "-s", "320x240", "-r", "25", "-i", "/dev/shm/ezl/job1/frames.rgba"}
	tests := []struct {
		name string
		m    Master
		o    WebPOptions
		want []string
	}{
		{
			name: "defaults, lossy with alpha",
			m:    testMaster(),
			o:    WebPOptions{},
			want: append(append([]string{}, raw...),
				"-c:v", "libwebp_anim", "-lossless", "0", "-q:v", "80", "-compression_level", "4",
				"-pix_fmt", "yuva420p", "-loop", "0", "-map_metadata", "-1", "-f", "webp", "out.webp"),
		},
		{
			// Loop 5 = NETSCAPE count 5 = 6 plays; the webp ANIM loop count is
			// the number of plays, so -loop 6.
			name: "explicit quality/level/loop, lossy without alpha: loop N becomes N+1 plays",
			m:    Master{Path: "/dev/shm/ezl/job1/frames.rgba", Width: 320, Height: 240, FPS: 25},
			o:    WebPOptions{Quality: 60, CompressionLevel: 2, Loop: 5},
			want: append(append([]string{}, raw...),
				"-c:v", "libwebp_anim", "-lossless", "0", "-q:v", "60", "-compression_level", "2",
				"-pix_fmt", "yuv420p", "-loop", "6", "-map_metadata", "-1", "-f", "webp", "out.webp"),
		},
		{
			name: "lossless: bgra, no -q:v; loop 2 = 3 plays",
			m:    testMaster(),
			o:    WebPOptions{Lossless: true, Quality: 90, CompressionLevel: 6, Loop: 2},
			want: append(append([]string{}, raw...),
				"-c:v", "libwebp_anim", "-lossless", "1", "-compression_level", "6",
				"-pix_fmt", "bgra", "-loop", "3", "-map_metadata", "-1", "-f", "webp", "out.webp"),
		},
		{
			name: "loop 1 (play twice) is -loop 2",
			m:    testMaster(),
			o:    WebPOptions{Loop: 1},
			want: append(append([]string{}, raw...),
				"-c:v", "libwebp_anim", "-lossless", "0", "-q:v", "80", "-compression_level", "4",
				"-pix_fmt", "yuva420p", "-loop", "2", "-map_metadata", "-1", "-f", "webp", "out.webp"),
		},
		{
			name: "clamps: quality > 100, level > 6, negative loop stays infinite",
			m:    testMaster(),
			o:    WebPOptions{Quality: 150, CompressionLevel: 9, Loop: -1},
			want: append(append([]string{}, raw...),
				"-c:v", "libwebp_anim", "-lossless", "0", "-q:v", "100", "-compression_level", "6",
				"-pix_fmt", "yuva420p", "-loop", "0", "-map_metadata", "-1", "-f", "webp", "out.webp"),
		},
		{
			name: "loop count is clamped to the ANIM chunk's uint16",
			m:    testMaster(),
			o:    WebPOptions{Loop: 100000},
			want: append(append([]string{}, raw...),
				"-c:v", "libwebp_anim", "-lossless", "0", "-q:v", "80", "-compression_level", "4",
				"-pix_fmt", "yuva420p", "-loop", "65535", "-map_metadata", "-1", "-f", "webp", "out.webp"),
		},
		{
			name: "single-frame master: still libwebp encoder, no -loop",
			m:    Master{Path: "/dev/shm/ezl/job1/frames.rgba", Width: 320, Height: 240, FPS: 25, Frames: 1, HasAlpha: true},
			o:    WebPOptions{Quality: 90},
			want: append(append([]string{}, raw...),
				"-frames:v", "1", "-c:v", "libwebp", "-lossless", "0", "-q:v", "90", "-compression_level", "4",
				"-pix_fmt", "yuva420p", "-map_metadata", "-1", "-f", "webp", "out.webp"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertArgs(t, WebPArgs(tc.m, tc.o, "out.webp"), tc.want)
		})
	}
}

func TestSimpleBuilders(t *testing.T) {
	assertArgs(t, VerifyDecodeArgs("out.gif"), []string{"-i", "out.gif", "-f", "null", "-"})
	assertArgs(t, FrameCountArgs("out.webp"), []string{"-i", "out.webp", "-map", "0:v:0", "-f", "null", "-"})
	assertArgs(t, ProbeArgs("/data/blobs/ab/abcd.mov"),
		[]string{"-v", "error", "-print_format", "json", "-show_format", "-show_streams", "/data/blobs/ab/abcd.mov"})
	assertArgs(t, AlphaScanArgs("in.gif", 0),
		[]string{"-i", "in.gif", "-frames:v", "60", "-vf", "format=rgba,alphaextract", "-f", "rawvideo", "-pix_fmt", "gray", "pipe:1"})
	assertArgs(t, AlphaScanArgs("in.gif", 8),
		[]string{"-i", "in.gif", "-frames:v", "8", "-vf", "format=rgba,alphaextract", "-f", "rawvideo", "-pix_fmt", "gray", "pipe:1"})
}

func TestFormatFloat(t *testing.T) {
	tests := []struct {
		in   float64
		want string
	}{
		{25, "25"},
		{12.5, "12.5"},
		{100.0 / 3, "33.333333"},
		{0.1 + 0.2, "0.3"},
		{2.000000004, "2"},
		{0, "0"},
		{-0.0000001, "0"},
		{29.97, "29.97"},
	}
	for _, tc := range tests {
		if got := formatFloat(tc.in); got != tc.want {
			t.Errorf("formatFloat(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStripSeekArgs(t *testing.T) {
	tests := []struct {
		in, want []string
	}{
		{nil, []string{}},
		{[]string{"-ss", "1", "-to", "2"}, []string{}},
		{[]string{"-c:v", "libvpx-vp9", "-ss", "1"}, []string{"-c:v", "libvpx-vp9"}},
		{[]string{"-ss", "1", "-t", "3", "-sseof", "-2", "-stream_loop", "-1"}, []string{"-stream_loop", "-1"}},
		{[]string{"-ss"}, []string{}}, // dangling flag never panics
	}
	for _, tc := range tests {
		if got := stripSeekArgs(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("stripSeekArgs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestFilterQuoting guards the single-quote shape ffmpeg needs so that
// min(iw,N) inside a filter option is parsed as an expression and not
// split at the comma; a shell is never involved so no other quoting exists.
func TestFilterQuoting(t *testing.T) {
	args := StillArgs("src.mov", testPlan(), 0, 480)
	filter := args[indexOf(args, "-filter_complex")+1]
	if !strings.Contains(filter, "scale=w='min(iw,480)':h=-1") {
		t.Fatalf("still filter lost its quoting: %s", filter)
	}
	if !strings.Contains(filter, ",select='gte(t,0)',") {
		t.Fatalf("still select expression lost its quoting: %s", filter)
	}
	if strings.ContainsAny(filter, "\"") {
		t.Fatalf("still filter must not contain double quotes: %s", filter)
	}
	// The alpha still scales premultiplied and hands rgba to the encoder.
	if !strings.Contains(filter, "premultiply=inplace=1,scale=") {
		t.Fatalf("alpha still must scale premultiplied: %s", filter)
	}
	if !strings.HasSuffix(filter, "unpremultiply=inplace=1,format=rgba[outs]") {
		t.Fatalf("alpha still must end in unpremultiply,format=rgba[outs]: %s", filter)
	}
	// Every still filter maps [outs] and puts tpad/select after the plan's
	// own output pad.
	if !strings.Contains(filter, "[out];[out]tpad=stop_mode=clone:stop_duration=") || args[indexOf(args, "-map")+1] != "[outs]" {
		t.Fatalf("still filter shape: %s (map %s)", filter, args[indexOf(args, "-map")+1])
	}
	gif := GIFArgs(testMaster(), GIFOptions{HasAlpha: true}, "o.gif")
	filter = gif[indexOf(gif, "-filter_complex")+1]
	if !strings.Contains(filter, "lut=c0='gte(val,128)*255'") {
		t.Fatalf("gif filter lost its quoting: %s", filter)
	}
}

func indexOf(args []string, s string) int {
	for i, a := range args {
		if a == s {
			return i
		}
	}
	return -1
}
