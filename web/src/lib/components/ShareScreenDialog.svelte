<script lang="ts">
	import { onMount } from 'svelte';
	import type { ShareAudio } from '#lib/streamAudio.ts';
	import type { ShareResolution, StreamMode } from '#lib/streamQuality.ts';

	// Local changes are discarded on cancel. The panel remembers confirmed settings.
	let { resolution, mode, sound, onchoose, onclose }: {
		resolution: ShareResolution;
		mode: StreamMode;
		sound: ShareAudio;
		onchoose: (resolution: ShareResolution, mode: StreamMode, sound: ShareAudio) => void;
		onclose: () => void;
	} = $props();

	let dialog: HTMLDialogElement;
	onMount(() => dialog.showModal());

	function choose() {
		dialog.close();
		onchoose(resolution, mode, sound);
	}
</script>

<dialog bind:this={dialog} aria-labelledby="share-title" {onclose}>
	<h2 id="share-title">Share your screen</h2>
	<div class="quality">
		<label>
			Stream mode
			<select aria-label="Stream mode" bind:value={mode} aria-describedby="mode-hint">
				<option value="motion">Motion</option>
				<option value="text">Text</option>
			</select>
		</label>
		<label>
			Resolution
			<select aria-label="Share resolution" bind:value={resolution}>
				<option value="auto">Auto</option>
				<option value="720p">720p</option>
				<option value="1080p">1080p</option>
				<option value="4k">4K</option>
			</select>
		</label>
	</div>
	<p id="mode-hint">
		{mode === 'text' ? 'Clearer text for code and documents, up to 15 fps.' : 'Smoother video and games, up to 30 fps.'}
	</p>
	<label>
		Share audio
		<select aria-label="Share audio" bind:value={sound} aria-describedby="audio-hint">
			<option value="off">No audio</option>
			<option value="tab">Tab audio</option>
			<option value="system">Computer audio</option>
		</select>
	</label>
	<p id="audio-hint" class:caution={sound === 'system'}>
		{#if sound === 'system'}
			Computer audio may include voices and notifications. Enable sound in the picker.
		{:else if sound === 'tab'}
			Select a browser tab and enable audio in the picker.
		{:else}
			Only video will be shared. Your mic setting stays the same.
		{/if}
	</p>
	<footer>
		<button onclick={() => dialog.close()}>Cancel</button>
		<button class="choose" onclick={choose}>Choose screen</button>
	</footer>
</dialog>

<style>
	dialog {
		margin: auto;
		width: min(380px, 92vw);
		max-height: 90dvh;
		overflow-y: auto;
		padding: 20px;
		border: 1px solid var(--border);
		border-radius: 12px;
		background: var(--bg-secondary);
		color: var(--text-primary);
		color-scheme: dark;
	}
	dialog::backdrop { background: #000a; }
	h2 { font-size: 18px; margin-bottom: 18px; }
	.quality { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
	label { display: block; min-width: 0; font-size: 13px; font-weight: 600; }
	select {
		display: block;
		width: 100%;
		margin-top: 6px;
		padding: 8px;
		color: inherit;
		font: 400 14px var(--font);
		border-radius: 6px;
		border: 1px solid var(--border);
		background: var(--bg-input);
		cursor: pointer;
	}
	p { margin: 6px 0 16px; color: var(--text-muted); font-size: 12px; line-height: 1.45; }
	.caution { color: #fbbf24; }
	footer { display: flex; justify-content: flex-end; gap: 8px; margin-top: 20px; }
	button { padding: 10px 14px; background: var(--bg-tertiary); border-radius: 6px; }
	.choose { background: var(--accent); color: var(--bg-primary); font-weight: 600; }
	.choose:hover { background: var(--accent-hover); }
	:is(select, button):focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
	@media (pointer: coarse) {
		select { font-size: 16px; }
		select, button { min-height: 44px; }
	}
</style>
