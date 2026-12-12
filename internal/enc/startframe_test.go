package enc

import (
	"testing"

	"github.com/duckautomata/ez-local-gif/internal/graph"
)

// startFrameFilter stands in for the compiler's rotation chain.
const startFrameFilter = "[0:v]fps=25,format=rgba,split[sh][st];[st]trim=start_frame=20[stt];[sh]trim=end_frame=20[shh];[stt][shh]concat=n=2:v=1:a=0[out]"

// startFramePlan is testPlan (trim 1.5..4, 62 frames at 25 fps) with a start
// frame.
func startFramePlan() *graph.Plan {
	p := testPlan()
	p.Filter = startFrameFilter
	p.StartFrame = 20
	return p
}

// TestStartFramePlansAreNeverSeeked: the rotation counts frames from the
// render's first one, so stills and the proxy — reversed or not — decode the
// render's own window: the plan's trim, no seek-back, no -itsoffset. The
// still is picked by output time (by index when reversed).
func TestStartFramePlansAreNeverSeeked(t *testing.T) {
	trimSeek := []string{"-ss", "1.5", "-to", "4", "-i", mainSrc}

	p := startFramePlan()
	want := cat(trimSeek, stillOut(stillFilter(startFrameFilter, "2", "0.98", alphaScale480)))
	assertArgs(t, StillArgs(mainSrc, p, 1, 480), want)
	assertArgs(t, StillArgsFromStart(mainSrc, p, 1, 480), want)

	rev := startFramePlan()
	rev.Reversed = true
	assertArgs(t, StillArgs(mainSrc, rev, 1, 0)[:len(trimSeek)], trimSeek)

	for _, p := range []*graph.Plan{p, rev} {
		// maxSeconds 1: without the start frame a reversed plan is seeked to its tail here.
		assertArgs(t, ProxyArgs(mainSrc, p, 0, 1, "p.webp")[:len(trimSeek)], trimSeek)
	}

	// An animated WebP stays entirely unseeked.
	unsafe := startFramePlan()
	unsafe.SeekUnsafe, unsafe.FilterTrim, unsafe.InputArgs = true, true, nil
	assertArgs(t, StillArgs(mainSrc, unsafe, 1, 0)[:2], []string{"-i", mainSrc})
}
