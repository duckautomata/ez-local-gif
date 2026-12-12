// Server-side renders of the source zone: where the URL field shows up.
import { render } from 'svelte/server';
import { afterEach, describe, expect, it } from 'vitest';
import type { Capabilities, ProbeInfo, Source } from '../lib/api';
import { resetFeatures, setFeatures } from '../lib/capabilities.svelte';
import { setSource } from '../lib/state.svelte';
import UploadZone from './UploadZone.svelte';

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
const html = () => render(UploadZone).body;
const FIELD = 'aria-label="URL of an image or video"';
const server = (urlInput: boolean): Capabilities => ({ tools: {}, limits: {}, rulesVersion: '1', features: { urlInput } });

describe('UploadZone URL field (SSR)', () => {
  afterEach(() => {
    resetFeatures();
    setSource(null);
  });

  it('is there while no source is loaded, and behind a button afterwards', () => {
    expect(html()).toContain(FIELD);
    setSource(src);
    expect(html()).not.toContain(FIELD);
    expect(html()).toMatch(/aria-expanded="false"[^>]*>From URL…</);
  });

  it('is gone when the server has no URL input', () => {
    setFeatures(server(false));
    expect(html()).not.toContain(FIELD);
    setSource(src);
    expect(html()).not.toContain('From URL…');
    setFeatures(server(true));
    expect(html()).toContain('From URL…');
  });
});
