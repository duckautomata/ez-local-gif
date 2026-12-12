package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/gif"
	"image/png"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/duckautomata/ez-local-gif/internal/recipe"
	"github.com/duckautomata/ez-local-gif/internal/store"
)

// putBounceGIF stores bounceGIF's clip: red, green, blue, white at 10 fps.
func putBounceGIF(t *testing.T, st *store.Store) string {
	t.Helper()
	data, info := bounceGIF(t)
	return putInfoBlob(t, st, data, "clip.gif", info)
}

func putInfoBlob(t *testing.T, st *store.Store, data []byte, name string, info recipe.ProbeInfo) string {
	t.Helper()
	b, err := st.PutBlob(bytes.NewReader(data), name)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetBlobInfo(b.Hash, info); err != nil {
		t.Fatal(err)
	}
	return b.Hash
}

// TestStartFrameRenderE2E: the render holds the same frames, starting at the
// chosen one — picture for picture in a frames export, with the count and the
// delays unchanged in a GIF — and a static export is that frame.
func TestStartFrameRenderE2E(t *testing.T) {
	m, st := videoManager(t)
	src := putBounceGIF(t, st)
	render := func(out recipe.Output) Job {
		t.Helper()
		return runJob(t, m, recipe.Recipe{Sources: []string{src}, Ops: []recipe.Op{op("startframe", `{"time":0.2}`)}, Output: out})
	}

	job := render(recipe.Output{Format: "frames"})
	for i, want := range []string{"blue", "white", "red", "green"} {
		name := fmt.Sprintf("f%05d.png", i+1)
		if got := stillClass(t, resultBytes(t, st, job, name)); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}

	job = render(recipe.Output{Format: "gif", Target: "attachment"})
	f := primaryFile(t, job)
	if f.Report == nil || !f.Report.OK {
		t.Errorf("report = %+v", f.Report)
	}
	g, err := gif.DecodeAll(bytes.NewReader(resultBytes(t, st, job, f.Name)))
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{10, 10, 10, 10}; !slices.Equal(g.Delay, want) {
		t.Errorf("delays %v, want %v", g.Delay, want)
	}

	job = render(recipe.Output{Format: "png"})
	if got := stillClass(t, resultBytes(t, st, job, primaryFile(t, job).Name)); got != "blue" {
		t.Errorf("png export shows %s, want blue (the start frame)", got)
	}
}

// TestStartFrameStillProxyE2E: every scrubber position shows the rotated
// clip's frame, both through the rewrite without the op (which shares the
// plain clip's memo) and — with a timed overlay, which rules it out — through
// the rotated plan itself.
func TestStartFrameStillProxyE2E(t *testing.T) {
	m, st := videoManager(t)
	src := putBounceGIF(t, st)
	var dot bytes.Buffer
	if err := png.Encode(&dot, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	asset := putInfoBlob(t, st, dot.Bytes(), "dot.png", recipe.ProbeInfo{Format: "png_pipe", Codec: "png", PixFmt: "rgba", Bits: 8,
		Width: 2, Height: 2, Frames: 1, HasAlpha: true, IsStill: true, Kind: recipe.KindImage})
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	out := recipe.Output{Format: "gif"}
	start := op("startframe", `{"time":0.3}`)

	for _, tc := range []struct {
		name string
		srcs []string
		ops  []recipe.Op
		want []string
	}{
		{"rewritten", []string{src}, []recipe.Op{start}, []string{"white", "red", "green", "blue"}},
		{"rewritten, behind a reverse", []string{src}, []recipe.Op{op("reverse", ""), start}, []string{"red", "white", "blue", "green"}},
		{"rotated plan", []string{src, asset}, []recipe.Op{start, op("overlay", `{"source":1,"x":0,"y":0,"start":0.1}`)}, []string{"white", "red", "green", "blue"}},
	} {
		for i, want := range tc.want {
			data, err := m.StillSources(ctx, tc.srcs, tc.ops, out, (float64(i)+0.5)/10, 0)
			if err != nil {
				t.Fatalf("%s: still %d: %v", tc.name, i, err)
			}
			if got := stillClass(t, data); got != want {
				t.Errorf("%s: frame %d = %s, want %s", tc.name, i, got, want)
			}
		}
		proxy, err := m.Proxy(ctx, tc.srcs, tc.ops, out, 0, 0)
		if err != nil || len(proxy) < 12 || string(proxy[8:12]) != "WEBP" {
			t.Errorf("%s: proxy %d bytes, err %v", tc.name, len(proxy), err)
		}
	}
}

// TestStartFrameAdmission: the frames held back in front of the start frame
// are judged against the cap where nothing else measures them (proxy, static
// export); a still is rewritten without the op and buffers nothing.
func TestStartFrameAdmission(t *testing.T) {
	st := newTestStore(t)
	src := bigSource(t, st) // 704 frames of 2560x1440: 145 fit the 2 GiB default
	m := NewManager(st, fakeTools, Options{Concurrency: 1})
	ctx := context.Background()
	gifOut := recipe.Output{Format: "gif"}
	fps := mustInfo(t, st, src).FPS
	at := func(frame int) []recipe.Op {
		b, _ := json.Marshal(recipe.StartFrameParams{Time: float64(frame) / fps})
		return []recipe.Op{{Kind: recipe.OpStartFrame, Params: b}}
	}

	_, err := m.Proxy(ctx, []string{src}, at(300), gifOut, 0, 0)
	checkAdmission(t, "proxy from frame 300", err, true)
	if err == nil || !strings.Contains(err.Error(), "the start-frame buffer of this preview") || !strings.Contains(err.Error(), "300 frames") {
		t.Errorf("proxy refusal = %v", err)
	}
	_, err = m.Proxy(ctx, []string{src}, at(20), gifOut, 0, 0)
	checkAdmission(t, "proxy from frame 20", err, false)
	_, err = m.Still(ctx, src, at(300), gifOut, 0.5, 0)
	checkAdmission(t, "still from frame 300", err, false)

	for frame, refused := range map[int]bool{300: true, 20: false} {
		j, err := m.Submit(recipe.Recipe{Sources: []string{src}, Ops: at(frame), Output: recipe.Output{Format: "png"}})
		if err != nil {
			t.Fatal(err)
		}
		fin := waitFinished(t, m, j.ID)
		if got := strings.Contains(fin.Error, "the start-frame buffer of this render"); got != refused {
			t.Errorf("png from frame %d: refused %v, want %v (%s)", frame, got, refused, fin.Error)
		}
	}
}
