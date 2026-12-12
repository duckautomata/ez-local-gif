<script lang="ts">
  import type { ProbeInfo } from '../../lib/api';
  import { caps } from '../../lib/capabilities.svelte';
  import { clamp, fmtSeconds, frameStart } from '../../lib/format';
  import { app, effectiveOps, planFPS, planFrames, startOffset, unrotatedFrame } from '../../lib/state.svelte';
  import NumField from '../NumField.svelte';
  import OpCard from '../OpCard.svelte';

  interface Props {
    info: ProbeInfo;
    /** start expanded (tests render the body server-side) */
    initialOpen?: boolean;
  }
  let { info, initialOpen = false }: Props = $props();

  // svelte-ignore state_referenced_locally -- the prop only seeds the initial state
  let open = $state(initialOpen);
  const ops = $derived(effectiveOps(app.ops, app.output));
  const fps = $derived(planFPS(info, ops, app.output));
  const total = $derived(planFrames(info, ops, app.output));
  const canStep = $derived(fps > 0 && total > 1);
  /** the chosen frame, 0-based in the clip without this op — also while the card is switched off */
  const chosen = $derived(startOffset(info, { ...ops, startFrame: { ...app.ops.startFrame, enabled: true } }, app.output));
  const on = $derived(app.ops.startFrame.enabled && chosen > 0);
  /** the same for the frame under the scrubber, which runs over the result (from the start frame) */
  const scrubbed = $derived(unrotatedFrame(info, ops, app.output, clamp(Math.round(app.ui.scrubFrame) || 0, 0, Math.max(0, total - 1))));
  const middle = $derived(Math.floor(total / 2));
  const summary = $derived(on ? `frame ${chosen + 1} of ${total} (${fmtSeconds(frameStart(chosen, fps))})` : 'frame 1');

  /** set: start on 0-based frame f; the scrubber goes to the start, which is then that frame. */
  function set(f: number) {
    if (!canStep) return;
    app.ops.startFrame.time = frameStart(clamp(Math.round(f), 0, total - 1), fps);
    app.ops.startFrame.enabled = true;
    app.ui.scrubFrame = 0;
  }
  function reset() {
    app.ops.startFrame = { enabled: false, time: 0 };
  }
</script>

<OpCard title="Change starting frame" {summary} bind:enabled={app.ops.startFrame.enabled} bind:open>
  <div class="row">
    <label class="field">
      <span>Start at frame (of {total})</span>
      <NumField bind:value={() => chosen + 1, (v) => set(v - 1)} min={1} max={Math.max(1, total)} disabled={!canStep} small />
    </label>
    <button
      type="button"
      class="sm"
      onclick={() => set(scrubbed)}
      disabled={!canStep}
      title="Start at the frame under the scrubber (frame {scrubbed + 1}, {fmtSeconds(frameStart(scrubbed, fps))})"
    >
      ◂ from scrubber
    </button>
    <button type="button" class="sm" onclick={() => set(middle)} disabled={!canStep} title="Start at frame {middle + 1}">Middle</button>
    <button type="button" class="sm ghost" onclick={reset}>Reset</button>
  </div>
  {#if !caps.features.startFrame}
    <p class="note">This server does not support changing the starting frame (an older ezlg) — the op will be rejected at render; update the server.</p>
  {/if}
  <p class="hint">
    {#if on}
      Plays frames {chosen + 1}–{total}, then {chosen === 1 ? 'frame 1' : `1–${chosen}`}, and loops there.
    {:else}
      Plays from the chosen frame to the end, then from the beginning up to it, and loops there.
    {/if}
    No frames are added or removed. Frames are counted after Trim, Frame rate, Speed, Reverse and Bounce, so set those first.
  </p>
</OpCard>
