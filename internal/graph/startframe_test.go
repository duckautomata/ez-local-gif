package graph

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/duckautomata/ez-local-gif/internal/recipe"
)

func startAt(t float64) recipe.Op {
	return op(recipe.OpStartFrame, recipe.StartFrameParams{Time: t})
}

// startChain is the filter text of a rotation by k frames at fps.
func startChain(k int, fps string) string {
	n := strconv.Itoa(k)
	return "format=rgba,split[sh][st];" +
		"[st]trim=start_frame=" + n + "[stt];" +
		"[sh]trim=end_frame=" + n + "[shh];" +
		"[stt][shh]concat=n=2:v=1:a=0,setpts=round(N/(" + fps + "*TB)),fps=" + fps + ":round=near"
}

func TestCompileStartFrame(t *testing.T) {
	const head = "[0:v]fps=29.97:round=down," // h264: 10 s at 29.97 fps, 299 frames
	tests := []struct {
		name string
		src  recipe.ProbeInfo
		ops  []recipe.Op
		out  recipe.Output
		want Plan
	}{
		{
			name: "rotates by the frame shown at the time",
			src:  h264, ops: []recipe.Op{startAt(5)}, out: webp(),
			want: Plan{
				Filter: head + startChain(149, "29.97") + ",format=rgba[out]",
				Width:  1280, Height: 720, FPS: 29.97, Duration: 10, Frames: 299, StartFrame: 149,
			},
		},
		{
			// 2/29.97 s rounded to the microsecond lies just under frame 2.
			name: "a frame-grid time keeps its frame",
			src:  h264, ops: []recipe.Op{startAt(0.066733)}, out: webp(),
			want: Plan{
				Filter: head + startChain(2, "29.97") + ",format=rgba[out]",
				Width:  1280, Height: 720, FPS: 29.97, Duration: 10, Frames: 299, StartFrame: 2,
			},
		},
		{
			name: "runs behind reverse and bounce wherever it sits, on the doubled clip",
			src:  h264, ops: []recipe.Op{startAt(15), reverse(), bounce()}, out: webp(),
			want: Plan{
				Filter: head + "format=rgba,reverse," + bounceChain(1) + "," + startChain(449, "29.97") + ",format=rgba[out]",
				Width:  1280, Height: 720, FPS: 29.97, Duration: 20, Frames: 598, StartFrame: 449,
				Reversed: true, Bounced: true,
			},
		},
		{
			name: "after the output fit, before the text",
			src:  h264, ops: []recipe.Op{startAt(1), text(recipe.TextParams{Text: "GG"})}, out: recipe.Output{Format: "webp", Width: 640},
			want: Plan{
				Filter: head + "scale=640:360:flags=lanczos," + startChain(29, "29.97") + ",format=rgba," + text1 + ",format=rgba[out]",
				Width:  640, Height: 360, FPS: 29.97, Duration: 10, Frames: 299, StartFrame: 29,
				TextFiles: []TextFile{{Placeholder: "__EZLG_TEXT_1__", Content: "GG"}},
			},
		},
		{
			name: "past the end wraps around (10 s + 1 s)",
			src:  h264, ops: []recipe.Op{startAt(11)}, out: webp(),
			want: Plan{
				Filter: head + startChain(329-299, "29.97") + ",format=rgba[out]",
				Width:  1280, Height: 720, FPS: 29.97, Duration: 10, Frames: 299, StartFrame: 30,
			},
		},
		{
			name: "several ops add up",
			src:  h264, ops: []recipe.Op{startAt(1), startAt(2)}, out: webp(),
			want: Plan{
				Filter: head + startChain(29+59, "29.97") + ",format=rgba[out]",
				Width:  1280, Height: 720, FPS: 29.97, Duration: 10, Frames: 299, StartFrame: 88,
			},
		},
		{
			name: "frame 0 emits nothing",
			src:  h264, ops: []recipe.Op{startAt(0.01)}, out: webp(),
			want: Plan{
				Filter: head + "format=rgba[out]",
				Width:  1280, Height: 720, FPS: 29.97, Duration: 10, Frames: 299,
			},
		},
		{
			name: "a whole turn emits nothing",
			src:  pngSeq, ops: []recipe.Op{startAt(6)}, out: webp(), // 60 frames at 10 fps
			want: Plan{
				InputArgs: seqArgs("10"), InputPattern: "%06d.png",
				Filter: seqHead200 + "fps=10:round=down,format=rgba[out]",
				Width:  200, Height: 100, FPS: 10, HasAlpha: true, Duration: 6, Frames: 60, SourceFPS: 10,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Compile(tc.src, tc.ops, tc.out)
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			want := tc.want
			want.OutLabel, want.Speed = "[out]", 1
			if want.SourceFPS == 0 {
				want.SourceFPS = tc.src.FPS
			}
			checkPlan3(t, got, &want)
			if got.StartFrame != want.StartFrame {
				t.Errorf("StartFrame = %d, want %d", got.StartFrame, want.StartFrame)
			}
		})
	}
}

func TestCompileStartFrameEdges(t *testing.T) {
	// A still has one frame to start on: silently nothing, as for reverse.
	p, err := Compile(still, []recipe.Op{startAt(3)}, webp())
	if err != nil || p.StartFrame != 0 || strings.Contains(p.Filter, "concat") {
		t.Errorf("still: plan %+v, err %v", p, err)
	}

	// An unknown frame count cannot wrap: the offset is used as it is.
	unknown := with(h264, func(i *recipe.ProbeInfo) { i.Duration, i.Frames = 0, 0 })
	p, err = Compile(unknown, []recipe.Op{startAt(100)}, webp())
	if err != nil || p.Frames != 0 || p.StartFrame != 2997 {
		t.Errorf("unknown length: plan %+v, err %v", p, err)
	}

	for _, tc := range []struct {
		name, params, want string
	}{
		{"negative", `{"time":-1}`, "op 0 (startframe): time must be >= 0 (got -1)"},
		{"not a number", `{"time":"x"}`, "op 0 (startframe): invalid params"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compile(h264, []recipe.Op{{Kind: recipe.OpStartFrame, Params: json.RawMessage(tc.params)}}, webp())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := Compile(unknown, []recipe.Op{startAt(math.MaxFloat64)}, webp()); err == nil {
		t.Error("an absurd offset on a clip of unknown length must be refused")
	}

	// The autocrop detection reads frames in any order: the op is ignored.
	d, err := CompileDetect([]recipe.ProbeInfo{h264}, []recipe.Op{startAt(5)})
	if err != nil || d.StartFrame != 0 || strings.Contains(d.Filter, "concat") {
		t.Errorf("detection plan %+v, err %v", d, err)
	}
}
