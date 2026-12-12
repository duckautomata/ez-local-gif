package enc_test

// Real-ffmpeg regression tests for the palette's last frame: palettegen's
// stats_mode=diff counts the pixels of the PREVIOUS frame whenever a frame
// arrives, so the last frame — and a picture held to the end — never reached
// the palette and was drawn in other colors. gifFilter ends the palette branch
// with frame 0 once more. Skips when ffmpeg is not on PATH.

import (
	"bytes"
	"image/color"
	"image/gif"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/duckautomata/ez-local-gif/internal/enc"
)

const palW, palH = 32, 24

var (
	palRed   = color.NRGBA{R: 255, A: 255}
	palGreen = color.NRGBA{G: 255, A: 255}
	palBlue  = color.NRGBA{B: 255, A: 255}
	palWhite = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	palClear = color.NRGBA{}
)

// writePaletteMaster writes one frame per color at 10 fps: the left half in
// that color, the right half transparent (alpha) or in the same color.
func writePaletteMaster(t *testing.T, dir string, alpha bool, frames []color.NRGBA) enc.Master {
	t.Helper()
	var buf []byte
	for _, c := range frames {
		for i := 0; i < palW*palH; i++ {
			p := c
			if alpha && i%palW >= palW/2 {
				p = palClear
			}
			buf = append(buf, p.R, p.G, p.B, p.A)
		}
	}
	path := filepath.Join(dir, "palette.rgba")
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	return enc.Master{Path: path, Width: palW, Height: palH, FPS: 10, Frames: len(frames), HasAlpha: alpha}
}

// shownColors plays the GIF and returns the color of a pixel in the left half
// of every frame, plus the frame delays in 1/100 s.
func shownColors(t *testing.T, path string) (shown []color.NRGBA, delays []int) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, canvas := range compositeGIF(g) {
		c := canvas[g.Config.Height/2*g.Config.Width+g.Config.Width/4]
		shown = append(shown, color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A})
	}
	return shown, g.Delay
}

// nearColor allows for palettegen averaging its boxes; the test colors are a
// whole channel apart.
func nearColor(a, b color.NRGBA) bool {
	if a.A != b.A {
		return false
	}
	d := func(x, y uint8) bool { return max(x, y)-min(x, y) <= 8 }
	return a.A == 0 || d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B)
}

func TestGIFPaletteCountsLastFrame(t *testing.T) {
	ff := ffmpegOrSkip(t)
	tests := []struct {
		name   string
		alpha  bool
		frames []color.NRGBA
		o      enc.GIFOptions
		want   []color.NRGBA // nil = frames
		delay  int           // 0 = 10
	}{
		{name: "opaque", frames: []color.NRGBA{palRed, palGreen, palBlue, palWhite}},
		{name: "alpha", alpha: true, frames: []color.NRGBA{palRed, palGreen, palBlue, palWhite}},
		{name: "alpha, complete frames", alpha: true, frames: []color.NRGBA{palRed, palGreen, palBlue, palWhite},
			o: enc.GIFOptions{CompleteFrames: true}},
		{name: "opaque, picture held to the end", frames: []color.NRGBA{palRed, palGreen, palWhite, palWhite, palWhite}},
		{name: "alpha, picture after a transparent lead-in", alpha: true, frames: []color.NRGBA{palClear, palClear, palWhite, palWhite}},
		{name: "two frames", frames: []color.NRGBA{palRed, palWhite}},
		{name: "one frame", frames: []color.NRGBA{palWhite}},
		{name: "one frame, alpha", alpha: true, frames: []color.NRGBA{palWhite}},
		{name: "last frame equals the first", frames: []color.NRGBA{palRed, palGreen, palRed}},
		// The variant's last frame is what counts: the branch is split after it.
		{name: "variant: half the rate, scaled down",
			frames: []color.NRGBA{palRed, palRed, palGreen, palGreen, palWhite, palWhite},
			o:      enc.GIFOptions{Variant: &enc.Variant{FPS: 5, Width: 16, Height: 12}},
			want:   []color.NRGBA{palRed, palGreen, palWhite}, delay: 20},
		{name: "stats_mode=full", frames: []color.NRGBA{palRed, palGreen, palBlue, palWhite},
			o: enc.GIFOptions{StatsMode: "full"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.o.HasAlpha = tc.alpha
			out := filepath.Join(dir, "out.gif")
			m := writePaletteMaster(t, dir, tc.alpha, tc.frames)
			if o, err := tryFF(ff, enc.GIFArgs(m, tc.o, out)); err != nil {
				t.Fatalf("GIFArgs: %v\n%s", err, o)
			}
			want, delay := tc.want, tc.delay
			if want == nil {
				want = tc.frames
			}
			if delay == 0 {
				delay = 10
			}
			got, delays := shownColors(t, out)
			// The repeated frame 0 is for the palette only.
			if len(got) != len(want) {
				t.Fatalf("%d frames, want %d", len(got), len(want))
			}
			for i := range want {
				if !nearColor(got[i], want[i]) {
					t.Errorf("frame %d is %v, want %v", i, got[i], want[i])
				}
				if delays[i] != delay {
					t.Errorf("frame %d delay %d, want %d", i, delays[i], delay)
				}
			}
		})
	}
}

// TestGIFPaletteLastFrameUpstream documents that the repeated frame is needed:
// without it the same command loses the last frame's color. An ffmpeg that
// counts the last frame itself is only logged (the repeat is harmless there).
func TestGIFPaletteLastFrameUpstream(t *testing.T) {
	ff := ffmpegOrSkip(t)
	dir := t.TempDir()
	m := writePaletteMaster(t, dir, false, []color.NRGBA{palRed, palGreen, palBlue, palWhite})
	out := filepath.Join(dir, "stock.gif")
	args := enc.GIFArgs(m, enc.GIFOptions{}, out)
	i := argIndex(args, "-filter_complex") + 1
	const repeat = "split=3[p1][p2][p3];[p3]trim=end_frame=1[p4];[p1][p4]concat=n=2:v=1:a=0,"
	if !strings.Contains(args[i], repeat) {
		t.Fatalf("the palette branch does not repeat frame 0: %s", args[i])
	}
	args[i] = strings.Replace(args[i], repeat, "split[p1][p2];[p1]", 1)
	if o, err := tryFF(ff, args); err != nil {
		t.Fatalf("stock palette graph: %v\n%s", err, o)
	}
	got, _ := shownColors(t, out)
	if last := got[len(got)-1]; nearColor(last, palWhite) {
		t.Log("this ffmpeg's stats_mode=diff counts the last frame: repeating frame 0 is not needed for it any more")
	} else {
		t.Logf("without the repeated frame the white last frame is drawn as %v: upstream behavior present", last)
	}
}
