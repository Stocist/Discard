<script lang="ts">
	import DeviceIcon from './DeviceIcon.svelte';
	import { getSessionContext, sessionLabel, type VoiceOwner } from '#lib/sessions.ts';
	import { getSocketContext } from '#lib/ws.ts';
	import { getVoiceChannelId, leaveVoice } from '#lib/voice.ts';

	const account = getSessionContext();
	const socket = getSocketContext();
	const list = $derived(account.list);
	const devices = $derived([...new Set(list?.sessions.map(s => s.kind) ?? [])]);
	const active = $derived(list?.voice);
	let dialog: HTMLDialogElement;
	let confirm = $state<VoiceOwner>();
	const ready = $derived(!account.reconnecting && !!list);

	function disconnect() {
		const ws = socket();
		if (!ready || !confirm || active?.ref !== confirm.ref || ws?.readyState !== WebSocket.OPEN) return;
		if (active.session_id === list?.self_id && getVoiceChannelId() === active.channel_id) leaveVoice();
		else ws.send(JSON.stringify({ type: 'session_end_voice', replace_ref: confirm.ref }));
		confirm = undefined;
	}
</script>

<button class="session-button" aria-label="Connected sessions" title="Connected sessions"
	aria-haspopup="dialog" onclick={() => dialog.showModal()}>
	{#each devices as kind}
		<DeviceIcon {kind} />
	{:else}
		<DeviceIcon kind="desktop" />
	{/each}
</button>

<dialog bind:this={dialog} class="sessions" aria-labelledby="session-heading" onclose={() => confirm = undefined}>
	<header>
		<h2 id="session-heading">Connected sessions</h2>
		<button class="close" aria-label="Close sessions" onclick={() => dialog.close()}>×</button>
	</header>
	{#if !ready}
		<p role="status">Checking connections…</p>
	{:else if list}
		<ul>
			{#each list.sessions as session (session.id)}
				<li class:in-call={active?.session_id === session.id}>
					<DeviceIcon kind={session.kind} />
					<div class="identity">
						<span>{sessionLabel(list, session)}</span>
						{#if session.id === list.self_id}<small>This tab</small>{/if}
					</div>
					{#if active?.session_id === session.id}<strong>In voice</strong>{/if}
				</li>
			{/each}
		</ul>
		{#if active && !list.sessions.some(s => s.id === active?.session_id)}
			<p role="status">Voice on {active.device || 'another device'} is reconnecting.</p>
		{/if}
		{#if confirm}
			{#if active?.ref === confirm.ref}
				<p>End voice on {confirm.session_id === list.self_id ? 'this tab' : confirm.device || 'the other device'}? Chat will stay connected.</p>
				<footer>
					<button onclick={() => confirm = undefined}>Cancel</button>
					<button class="danger" onclick={disconnect}>End call</button>
				</footer>
			{:else}
				<p>The active call has changed.</p>
				<footer><button onclick={() => confirm = undefined}>Back</button></footer>
			{/if}
		{:else if active}
			<footer><button onclick={() => confirm = active}>Disconnect voice</button></footer>
		{/if}
	{/if}
</dialog>

<style>
	button { color: var(--text-primary); cursor: pointer; }
	.session-button { display: flex; align-items: center; gap: 3px; color: var(--accent); padding: 6px; min-height: 36px; border-radius: 6px; }
	.session-button:hover, .close:hover { background: var(--bg-hover); }
	.sessions { margin: auto; padding: 18px; width: min(375px, 92vw); max-height: 90dvh; overflow-y: auto; border-radius: 12px; color: var(--text-primary); background: var(--bg-secondary); border: 1px solid var(--border); }
	.sessions::backdrop { background: #000a; }
	header, li, footer { display: flex; align-items: center; gap: 10px; }
	header { justify-content: space-between; margin-bottom: 10px; }
	h2 { font-size: 17px; }
	.close { border-radius: 6px; font-size: 23px; line-height: 30px; width: 30px; }
	li { padding: 12px 0; border-top: 1px solid var(--border); color: var(--text-muted); }
	.in-call, strong { color: var(--accent); }
	.identity { flex: 1; color: var(--text-primary); font-size: 14px; }
	strong, small { font-size: 12px; }
	small { display: block; color: var(--text-muted); margin-top: 2px; }
	p { font-size: 14px; line-height: 1.45; margin-top: 10px; }
	footer { justify-content: flex-end; margin-top: 14px; }
	footer button { background: var(--bg-tertiary); padding: 9px 12px; border-radius: 6px; }
	.danger { background: #b91c1c; color: #fff; }
</style>
