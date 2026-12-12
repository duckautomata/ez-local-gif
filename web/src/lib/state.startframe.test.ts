// The startframe op: serialisation, the frame it lands on (startOffset mirrors
// graph.Plan.StartFrame) and the scrubber helpers, which count from the start
// frame and must undo the rotation before they map to source time.
import { beforeEach, describe, expect, it } from 'vitest';
import type { ProbeInfo } from './api';
import { batchOpsCfg } from './batch.svelte';
import { defaultOutput, type OutputCfg } from './presets';
import { buildOps, defaultOps, forwardFrame, frameWindow, planFrames, planMaster, startOffset, unrotatedFrame, type OpsCfg } from './state.svelte';

const clip: ProbeInfo = {
  format: 'mov',
  codec: 'prores',
  pixFmt: 'yuva444p10le',
  bits: 10,
  width: 320,
  height: 240,
  fps: 25,
  duration: 2,
  frames: 50,
  hasAlpha: true,
  hasAudio: false,
  isStill: false,
  kind: 'video',
  premultiplied: false,
};

let ops: OpsCfg;
let out: OutputCfg;
beforeEach(() => {
  ops = defaultOps(clip);
  out = defaultOutput();
});

describe('startframe op', () => {
  it('is emitted after reverse and bounce, only when on and past frame 1', () => {
    expect(buildOps(ops)).toEqual([]);
    ops.startFrame = { enabled: true, time: 0 };
    expect(buildOps(ops)).toEqual([]);
    ops.startFrame = { enabled: false, time: 1 };
    expect(buildOps(ops)).toEqual([]);
    ops.startFrame = { enabled: true, time: 2 / 30 };
    ops.reverse = true;
    ops.bounce = true;
    expect(buildOps(ops)).toEqual([{ kind: 'reverse' }, { kind: 'bounce' }, { kind: 'startframe', params: { time: 0.066667 } }]);
    expect(buildOps(ops, { cropPreview: true })).toEqual([]); // crop mode shows the plain source
  });

  it('is per clip: a batch row never carries it', () => {
    ops.startFrame = { enabled: true, time: 1 };
    expect(buildOps(batchOpsCfg(ops, false))).toEqual([]);
  });

  it('every frame of the grid round-trips through its µs time, at awkward rates too', () => {
    for (const fps of [10, 23.976, 25, 29.97, 30, 50]) {
      const info = { ...clip, fps, frames: 60, duration: 60 / fps };
      const total = planFrames(info, ops, out);
      for (let f = 1; f < total; f++) {
        ops.startFrame = { enabled: true, time: f / fps };
        expect(startOffset(info, ops, out)).toBe(f);
      }
    }
  });

  it('wraps past the end and is 0 without a second frame', () => {
    ops.startFrame = { enabled: true, time: 2.2 }; // 50 frames: frame 55 = 5
    expect(startOffset(clip, ops, out)).toBe(5);
    expect(startOffset({ ...clip, isStill: true, duration: 0, frames: 1, kind: 'image' }, ops, out)).toBe(0);
    ops.startFrame.enabled = false;
    expect(startOffset(clip, ops, out)).toBe(0);
  });
});

describe('scrubber mapping with a start frame', () => {
  it('output frame 0 is the start frame, the last one the frame before it', () => {
    ops.startFrame = { enabled: true, time: 1 }; // frame 25 of 0..49
    expect(planFrames(clip, ops, out)).toBe(50);
    expect([0, 24, 25, 49].map((i) => unrotatedFrame(clip, ops, out, i))).toEqual([25, 49, 0, 24]);
    expect(forwardFrame(clip, ops, out, 0)).toBe(25);
    expect(frameWindow(clip, ops, out, 0)).toEqual({ start: 1, end: 1.04 });
    expect(frameWindow(clip, ops, out, 24)).toEqual({ start: 1.96, end: 0 }); // the source's last frame
    expect(frameWindow(clip, ops, out, 25)).toEqual({ start: 0, end: 0.04 });
  });

  it('is undone before the bounce and reverse folds', () => {
    ops.bounce = true; // 0..49, 49..0
    ops.startFrame = { enabled: true, time: 3 }; // frame 75 = the mirror of 24
    expect(forwardFrame(clip, ops, out, 0)).toBe(24);
    expect(forwardFrame(clip, ops, out, 25)).toBe(0); // frame 0 again
    ops.reverse = true; // 49..0, 0..49
    expect(forwardFrame(clip, ops, out, 0)).toBe(25);
  });
});

describe('planMaster with a start frame', () => {
  it('a png export counts the frames held in front of the start frame, like jobs.previewBufferFrames', () => {
    out = { ...out, preset: 'custom', format: 'png', width: 0, height: 0 };
    ops.startFrame = { enabled: true, time: 1 };
    expect(planMaster(clip, ops, out)).toMatchObject({ frames: 1, bufferFrames: 25 });
    ops.bounce = true;
    expect(planMaster(clip, ops, out)).toMatchObject({ bufferFrames: 100 });
    ops.bounce = false;
    ops.reverse = true;
    expect(planMaster(clip, ops, out)).toMatchObject({ bufferFrames: 50 });
  });
});
