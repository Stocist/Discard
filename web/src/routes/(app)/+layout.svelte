<script lang="ts">
	import { onMount, setContext } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import ServerSidebar from '#lib/components/ServerSidebar.svelte';
	import InstallPrompt from '#lib/components/InstallPrompt.svelte';
	import { ApiError, fetchMe } from '#lib/api.ts';
	import { keepWSConnection, setSocketContext } from '#lib/ws.ts';
	import { clearTabSession, setSessionContext, takeReloadHint, type ReloadCall, type SessionList } from '#lib/sessions.ts';
	import { leaveVoice, getVoiceChannelId, getVoiceLocation, joinVoice, setCallReference, subscribeVoice } from '#lib/voice.ts';
	import { initializeBlockState } from '#lib/blocks.ts';

	let { children } = $props();

	let sidebarOpen = $state(false);
	let authenticated = $state(false);
	let retrying = $state(false);
	let reconnecting = $state(false);

	let userId = $state('');
	let sessions = $state<SessionList>();
	let reloadCall: ReloadCall | undefined;
	let movedDialog = $state<HTMLDialogElement>();
	let callVersion = $state(0);
	$effect(() => subscribeVoice(() => { callVersion++; }));
	const callLocation = $derived.by(() => { void callVersion; return getVoiceLocation(); });
	setSessionContext({
		get userId() { return userId; },
		get list() { return sessions; },
		get reconnecting() { return reconnecting; }
	});

	let sharedWs = $state<WebSocket>();
	setSocketContext(() => sharedWs);

	function resetIdentity() {
		// Stop capture before pagehide can save another automatic rejoin.
		leaveVoice();
		clearTabSession(userId);
		reloadCall = undefined;
		sharedWs = undefined;
		sessions = undefined;
		authenticated = false;
		// A full navigation clears in-memory messages and block state too.
		window.location.replace('/');
	}

	$effect(() => {
		if (!authenticated) return;
		return keepWSConnection(
			userId,
			resetIdentity,
			(ws) => { sharedWs = ws; },
			(pending) => { reconnecting = pending; },
			(list) => {
				sessions = list;
				if (list.voice?.session_id === list.self_id) {
					setCallReference(list.voice.channel_id, list.voice.ref);
				}

				// Consume the intent exactly once. A different call always wins
				// over a reload, even if it began while the page was loading.
				const hint = reloadCall;
				reloadCall = undefined;
				if (!hint || !sharedWs || getVoiceChannelId()) return;
				if (list.voice && list.voice.ref !== hint.ref) return;
				joinVoice(sharedWs, hint.channelId, {
					userId, serverId: hint.serverId, channelName: hint.channelName,
					replaceRef: list.voice?.ref, restore: hint
				});
			},
			(reason) => {
				if (reason === 'replaced' || (reason === 'not_found' && sessions?.voice && sessions.voice.session_id !== sessions.self_id)) {
					if (movedDialog && !movedDialog.open) movedDialog.showModal();
				}
			}
		);
	});

	// Share sidebar state with child pages via context
	const sidebarState = {
		get open() { return sidebarOpen; },
		close() { sidebarOpen = false; }
	};
	setContext('mobileSidebar', sidebarState);

	// Close sidebar on navigation (e.g. when user taps a channel on mobile)
	let lastPath = $state('');
	$effect(() => {
		const currentPath = page.url.pathname;
		if (lastPath && currentPath !== lastPath) {
			sidebarOpen = false;
		}
		lastPath = currentPath;
	});

	onMount(() => {
		let cancelled = false;
		let timer: ReturnType<typeof setTimeout>;
		async function signIn() {
			try {
				const user = await fetchMe();
				if (!user?.id || cancelled) return;
				userId = user.id;
				await initializeBlockState();
				if (!cancelled) {
					reloadCall = takeReloadHint(userId);
					authenticated = true;
				}
			} catch (error) {
				if (cancelled) return;
				if (error instanceof ApiError && error.status === 401) {
					void goto('/login?reason=unauthenticated', { replace: true });
					return;
				}
				// A temporary route failure must not leave the app stuck on
				// its loading screen or show chat before privacy data loads.
				retrying = true;
				timer = setTimeout(signIn, 3000);
			}
		}
		void signIn();
		function hideCachedPage(event: PageTransitionEvent) {
			// Wait for a new identity handshake on back/forward restoration.
			if (event.persisted) sharedWs = undefined;
		}
		window.addEventListener('pagehide', hideCachedPage);
		return () => {
			window.removeEventListener('pagehide', hideCachedPage);
			cancelled = true;
			leaveVoice();
			clearTimeout(timer);
		};
	});
</script>

{#if authenticated && sharedWs}
	<div class="app-shell">
		{#if !sidebarOpen}
			<button class="hamburger" onclick={() => (sidebarOpen = true)} aria-label="Open sidebar">
				<span class="hamburger-icon">&#x2630;</span>
			</button>
		{/if}

		<ServerSidebar />

		{#if sidebarOpen}
			<button class="sidebar-close" onclick={() => (sidebarOpen = false)} aria-label="Close sidebar">
				<span class="hamburger-icon">&#x2715;</span>
			</button>
			<!-- svelte-ignore a11y_no_static_element_interactions -->
			<div class="sidebar-backdrop" onclick={() => (sidebarOpen = false)} onkeydown={() => {}}></div>
		{/if}

		<div class="main-content">
			{@render children()}
		</div>

		{#if callLocation && callLocation.serverId !== page.params.serverId}
			<div class="away-call">
				<button class="return" onclick={() => callLocation && goto(callLocation.returnPath)}>Return to {callLocation.channelName}</button>
				<button onclick={leaveVoice}>Disconnect</button>
			</div>
		{/if}
		<dialog bind:this={movedDialog} aria-labelledby="moved-title" class="moved-call">
			<h2 id="moved-title">You joined voice on another device</h2>
			<p>This tab left the call. Your microphone, camera and screen sharing here are off.</p>
			<button onclick={() => movedDialog?.close()}>Got it</button>
		</dialog>
		{#if reconnecting}
			<div class="reconnecting" role="status">Reconnecting to Discard…</div>
		{/if}
		<InstallPrompt />
	</div>
{:else}
	<div class="loading" role="status">{retrying || reconnecting ? 'Reconnecting to Discard…' : 'Loading...'}</div>
{/if}

<style>
	.loading {
		flex: 1;
		display: flex;
		align-items: center;
		justify-content: center;
		height: 100vh;
		height: 100dvh;
		color: var(--text-muted);
	}

	.away-call {
		position: fixed;
		z-index: 70;
		top: calc(7px + var(--safe-top));
		left: 50%;
		transform: translateX(-50%);
		display: flex;
		max-width: calc(100vw - 108px);
		border-radius: 8px;
		background: var(--bg-secondary);
		border: 1px solid var(--border);
	}
	.away-call button, .moved-call button {
		color: var(--text-primary);
		padding: 9px 12px;
		font-size: 13px;
		cursor: pointer;
	}
	.away-call .return { color: var(--accent); overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
	.moved-call {
		margin: auto;
		width: min(375px, 90vw);
		background: var(--bg-secondary);
		color: var(--text-primary);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 20px;
	}
	.moved-call::backdrop { background: #000a; }
	.moved-call h2 { font-size: 18px; }
	.moved-call p { margin: 10px 0 18px; line-height: 1.5; font-size: 14px; }
	.moved-call button { display: block; margin-left: auto; font-weight: 600; background: var(--accent); border-radius: 6px; color: var(--bg-primary); }

	.reconnecting {
		position: fixed;
		top: calc(8px + var(--safe-top));
		left: 50%;
		transform: translateX(-50%);
		background: var(--bg-tertiary);
		color: var(--text-primary);
		padding: 6px 12px;
		border-radius: 6px;
		font-size: 13px;
		z-index: 80;
		pointer-events: none;
	}

	.app-shell {
		display: flex;
		height: 100vh;
		height: 100dvh;
		width: 100vw;
		padding: var(--safe-top) var(--safe-right) var(--safe-bottom) var(--safe-left);
		overflow: hidden;
		position: relative;
	}

	.main-content {
		flex: 1;
		display: flex;
		min-width: 0;
		overflow: hidden;
	}

	.hamburger {
		display: none;
		position: fixed;
		top: calc(8px + var(--safe-top));
		left: calc(8px + var(--safe-left));
		z-index: 60;
		width: 36px;
		height: 36px;
		border-radius: 6px;
		background: var(--bg-secondary);
		align-items: center;
		justify-content: center;
		border: 1px solid var(--border);
	}

	.hamburger-icon {
		font-size: 18px;
		line-height: 1;
	}

	.sidebar-close {
		display: none;
	}

	.sidebar-backdrop {
		display: none;
	}

	@media (max-width: 768px) {
		.app-shell {
			/* Keep space beside the drawer for the close button, even at 320px. */
			--bar-width: calc(72px + var(--safe-left));
			--channels-width: min(240px, 100vw - var(--bar-width) - 52px - var(--safe-right));
		}

		.hamburger {
			display: flex;
		}

		.sidebar-close {
			display: flex;
			position: fixed;
			top: calc(8px + var(--safe-top));
			left: calc(var(--bar-width) + var(--channels-width) + 8px);
			z-index: 55;
			width: 36px;
			height: 36px;
			border-radius: 6px;
			background: var(--bg-secondary);
			align-items: center;
			justify-content: center;
			border: 1px solid var(--border);
		}

		.sidebar-backdrop {
			display: block;
			position: fixed;
			inset: 0;
			background: rgba(0, 0, 0, 0.5);
			z-index: 40;
		}
	}

	@media (min-width: 769px) and (max-width: 1024px) {
		.hamburger {
			display: none;
		}
	}
</style>
