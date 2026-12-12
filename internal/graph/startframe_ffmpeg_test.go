package graph_test

// Real-ffmpeg checks of the startframe op: a numbered clip is rotated and the
// frame identities read back off the rendered master — same frames, same
// count, starting at the chosen one. Skips when ffmpeg is not on PATH.

import (
	"fmt"
	"image"
	"image/color"
	"slices"
	"testing"

	"github.com/duckautomata/ez-local-gif/internal/recipe"
)

func TestStartFramePixels(t *testing.T) {
	ff := ffmpegOrSkip(t)
	dir := t.TempDir()
	const n = 10
	frames := make([]image.Image, n)
	for i := range frames {
		frames[i] = solid(16, 16, color.NRGBA{R: uint8(i + 1), G: 200, A: 255})
	}
	startAt := func(f int, fps float64) recipe.Op {
		return recipe.Op{Kind: recipe.OpStartFrame, Params: fmt.Appendf(nil, `{"time":%.6f}`, float64(f)/fps)}
	}
	trim := recipe.Op{Kind: recipe.OpTrim, Params: []byte(`{"start":0.2,"end":0.5}`)}
	bounce, reverse := recipe.Op{Kind: recipe.OpBounce}, recipe.Op{Kind: recipe.OpReverse}

	fwd := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	rev := slices.Clone(fwd)
	slices.Reverse(rev)
	// rotate is the expected result: s from index k, then what came before.
	rotate := func(s []int, k int) []int { return slices.Concat(s[k:], s[:k]) }

	type tcase struct {
		name string
		fps  int
		ops  []recipe.Op
		want []int
	}
	cases := []tcase{
		{"trimmed to 2..4, from 3", 10, []recipe.Op{trim, startAt(1, 10)}, []int{3, 4, 2}},
		{"reversed, from its frame 3", 10, []recipe.Op{startAt(3, 10), reverse}, rotate(rev, 3)},
		{"bounced, from the mirrored half", 10, []recipe.Op{bounce, startAt(13, 10)}, rotate(slices.Concat(fwd, rev), 13)},
	}
	// Every start frame at rates whose period is not a round number: the last
	// one (a one-frame first segment) is what concat mistimes on its own.
	for _, fps := range []int{10, 24, 30, 60} {
		for k := 1; k < n; k++ {
			cases = append(cases, tcase{fmt.Sprintf("%d fps from frame %d", fps, k), fps, []recipe.Op{startAt(k, float64(fps))}, rotate(fwd, k)})
		}
	}
	clips := map[int]string{}
	infos := map[int]recipe.ProbeInfo{}
	for _, tc := range cases {
		if clips[tc.fps] == "" {
			clips[tc.fps], infos[tc.fps] = pngClip(t, ff, dir, fmt.Sprintf("idx%d", tc.fps), frames, tc.fps, false)
		}
		t.Run(tc.name, func(t *testing.T) {
			p := compileSrcs(t, []recipe.ProbeInfo{infos[tc.fps]}, tc.ops, recipe.Output{Format: "webp"})
			var got []int
			for _, f := range p3Render(t, ff, clips[tc.fps], p, nil, nil) {
				got = append(got, int(pixel(f, 16, 8, 8)[0])-1)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("rendered source frames %v, want %v", got, tc.want)
			}
			if p.Frames != len(tc.want) {
				t.Errorf("plan Frames %d, want %d", p.Frames, len(tc.want))
			}
		})
	}
}
