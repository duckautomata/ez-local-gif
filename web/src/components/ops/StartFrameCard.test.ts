// Server-side renders of the Change starting frame card.
import { render } from 'svelte/server';
import { beforeEach, describe, expect, it } from 'vitest';
import type { ProbeInfo, Source } from '../../lib/api';
import { resetFeatures, setFeatures } from '../../lib/capabilities.svelte';
import { app, setSource } from '../../lib/state.svelte';
import StartFrameCard from './StartFrameCard.svelte';
import TrimCard from './TrimCard.svelte';

const info: ProbeInfo = {
  format: 'gif',
  codec: 'gif',
  pixFmt: 'bgra',
  bits: 8,
  width: 64,
  height: 64,
  fps: 25,
  duration: 2,
  frames: 50,
  hasAlpha: true,
  hasAudio: false,
  isStill: false,
  kind: 'animation',
  premultiplied: false,
};
const src: Source = { hash: 'a'.repeat(64), name: 'clip.gif', size: 100, info };
const html = (initialOpen = false) => render(StartFrameCard, { props: { info, initialOpen } }).body;

describe('StartFrameCard (SSR)', () => {
  beforeEach(() => {
    resetFeatures();
    setSource(src);
  });

  it('starts on frame 1 and names the play order once a frame is chosen', () => {
    expect(html()).toContain('frame 1');
    app.ops.startFrame = { enabled: true, time: 1 };
    expect(html()).toContain('frame 26 of 50 (1.00 s)');
    const out = html(true);
    expect(out).toMatch(/<input[^>]*value="26"/);
    expect(out).toContain('Plays frames 26–50, then 1–25, and loops there.');
  });

  it('"from scrubber" counts from the current start frame, so it names the clip’s own frame', () => {
    app.ui.scrubFrame = 9;
    expect(html(true)).toContain('frame under the scrubber (frame 10, 0.36 s)');
    app.ops.startFrame = { enabled: true, time: 1 };
    expect(html(true)).toContain('frame under the scrubber (frame 35, 1.36 s)');
    app.ui.scrubFrame = 30; // past the seam
    expect(html(true)).toContain('frame under the scrubber (frame 6, 0.20 s)');
  });

  it('Trim "from scrubber" follows the frame on screen, not its position', () => {
    app.ops.startFrame = { enabled: true, time: 1 };
    app.ui.scrubFrame = 24; // the source's last frame, in the middle of the scrubber
    let out = render(TrimCard, { props: { info, initialOpen: true } }).body;
    expect(out).toContain('1.96 s of the source');
    expect(out).toContain('End after the last frame (to the end)');
    app.ui.scrubFrame = 49; // the last position is source frame 25
    out = render(TrimCard, { props: { info, initialOpen: true } }).body;
    expect(out).toContain('0.96 s of the source');
    expect(out).not.toContain('End after the last frame (to the end)');
  });

  it('says so on a server without the op', () => {
    expect(html(true)).not.toContain('does not support');
    setFeatures({ features: { bounce: true }, formats: ['gif', 'mp4'] } as never);
    expect(html(true)).toContain('does not support changing the starting frame');
    resetFeatures();
  });
});
