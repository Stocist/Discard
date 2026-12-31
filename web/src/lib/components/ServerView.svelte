<script lang="ts">
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { ApiError, getServer, listChannels, listMembers, fetchMe, getUnreadCounts, markChannelRead } from '#lib/api.ts';
	import { getSocketContext, subscribeAppEvents } from '#lib/ws.ts';
	import { getVoiceLocation, getScreenShareChannelId, subscribeScreenShare, getRemoteScreenStream } from '#lib/voice.ts';
	import type { Channel, Server, ServerMember, User } from '#lib/types.ts';
	import ChannelSidebar from '#lib/components/ChannelSidebar.svelte';
	import ChatView from '#lib/components/ChatView.svelte';
	import MemberSidebar from '#lib/components/MemberSidebar.svelte';
	import ScreenShareViewer from '#lib/components/ScreenShareViewer.svelte';

	const serverId = $derived(page.params.serverId ?? '');
	const channelId = $derived(page.params.channelId ?? '');

	let loadedServerId = $state('');
	let channels = $state<Channel[]>([]);
	let members = $state<ServerMember[]>([]);
	let serverName = $state('');
	let server = $state<Server | undefined>(undefined);
	let currentUser = $state<User | null>(null);
	let unreadCounts = $state<Record<string, number>>({});
	let showMembers = $state(true);
	const socket = getSocketContext();

	const currentUserId = $derived(currentUser?.id ?? '');
	const isOwner = $derived(!!server && currentUserId === server.owner_id);
	const currentChannel = $derived(channels.find(c => c.id === channelId));
	const channelName = $derived(currentChannel?.name ?? 'unknown');

	$effect(() => {
		fetchMe().then(u => { currentUser = u; }).catch(() => {});
	});

	// A refresh after a disconnect is authoritative. A slower response for
	// an old route or an earlier revision must not undo a later event.
	$effect(() => {
		const sid = serverId;
		if (!sid) return;
		let revision = 0;
		let countsRevision = 0;
		let countsTimer: ReturnType<typeof setTimeout> | undefined;

		async function refresh() {
			const id = ++revision;
			try {
				const [srv, chans, mems] = await Promise.all([
					getServer(sid), listChannels(sid), listMembers(sid)
				]);
				if (id !== revision || sid !== serverId) return;
				loadedServerId = sid;
				server = srv;
				serverName = srv.name;
				channels = chans;
				members = mems;
				// Reconcile a deep link after deletion or reconnect. Never
				// redirect a device that is still viewing a valid text channel.
				if (!chans.some(c => c.id === channelId && c.type !== 'voice')) {
					const first = chans.find(c => c.type !== 'voice');
					const dest = first ? `/servers/${sid}/channels/${first.id}` : `/servers/${sid}`;
					if (first || channelId) void goto(dest + page.url.search, { replace: true });
				}
			} catch (error) {
				if (id !== revision || sid !== serverId) return;
				if (error instanceof ApiError && [403, 404].includes(error.status)) {
					void goto('/', { replace: true });
				} else console.error('Failed to refresh server:', error);
			}
		}

		// Coalesce bursts of posts, reads from other devices and deletes into
		// a single authoritative count. Never subscribe to the other chats.
		function refreshCounts() {
			const id = ++countsRevision;
			clearTimeout(countsTimer);
			countsTimer = setTimeout(async () => {
				try {
					const counts = await getUnreadCounts(sid);
					if (id === countsRevision && serverId === sid) unreadCounts = counts;
				} catch (error) {
					console.error('Failed to refresh unread counts:', error);
				}
			}, 40);
		}

		void refresh();
		refreshCounts();
		const unsubscribe = subscribeAppEvents(event => {
			switch (event.type) {
				case 'sync':
					void refresh();
					refreshCounts();
					if (channelId && !document.hidden) void markChannelRead(channelId).catch(() => {});
					break;
				case 'server_update':
					if (event.server.id === sid) void refresh();
					break;
				case 'member_joined':
				case 'member_left':
				case 'channel_delete':
					if (event.server_id === sid) void refresh();
					break;
				case 'channel_create':
				case 'channel_update':
					if (event.channel.server_id === sid) void refresh();
					break;
				case 'channel_activity':
				case 'channel_read':
					if (event.channel_id === channelId && event.type === 'channel_activity' && !document.hidden) {
						void markChannelRead(channelId).catch(() => {});
					} else if (channels.some(c => c.id === event.channel_id)) refreshCounts();
					break;
			}
		});
		return () => {
			unsubscribe();
			revision++;
			countsRevision++;
			clearTimeout(countsTimer);
		};
	});

	$effect(() => {
		const cid = channelId;
		if (!cid || document.hidden) return;
		void markChannelRead(cid).catch(() => {});
	});

	function handleServerDelete() {
		goto('/');
	}

	function toggleMembers() {
		showMembers = !showMembers;
	}

	// Screen share state for showing viewer
	let screenShareState = $state(0);
	$effect(() => {
		return subscribeScreenShare(() => { screenShareState++; });
	});
	const screenShareChannelId = $derived.by(() => { screenShareState; return getScreenShareChannelId(); });
	const hasRemoteScreen = $derived.by(() => { screenShareState; return getRemoteScreenStream() !== null; });
	const showScreenViewer = $derived(screenShareChannelId !== null && hasRemoteScreen && getVoiceLocation()?.serverId === serverId);
</script>

<ChannelSidebar
	{serverId}
	bind:channels
	bind:serverName
	bind:server
	{isOwner}
	onserverdelete={handleServerDelete}
	{unreadCounts}
	bind:currentUser
	ws={socket()}
/>

<div class="chat-area">
	{#if showScreenViewer && screenShareChannelId}
		<ScreenShareViewer channelId={screenShareChannelId} />
	{/if}
	{#if channelId && loadedServerId === serverId && currentChannel && currentChannel.type !== 'voice'}
		<ChatView {channelId} {channelName} onToggleMembers={toggleMembers} ws={socket()} />
	{:else if !channelId && loadedServerId === serverId && !channels.some(c => c.type !== 'voice')}
		<p class="placeholder">No text channels yet.</p>
	{/if}
</div>

<MemberSidebar {members} visible={showMembers} {currentUserId} />

<style>
	.chat-area {
		flex: 1;
		display: flex;
		flex-direction: column;
		min-width: 0;
		overflow: hidden;
	}
	.placeholder {
		margin: auto;
		color: var(--text-muted);
	}
</style>
