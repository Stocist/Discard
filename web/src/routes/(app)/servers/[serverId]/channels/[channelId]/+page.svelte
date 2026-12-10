<script lang="ts">
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { getServer, listChannels, listMembers, fetchMe, getUnreadCounts, markChannelRead } from '$lib/api';
	import { subscribeUnread, subscribeMemberJoined, keepWSConnection } from '$lib/ws';
	import { leaveVoice, getVoiceChannelId, getScreenShareChannelId, subscribeScreenShare, getRemoteScreenStream } from '$lib/voice';
	import type { Channel, Server, ServerMember, User } from '$lib/types';
	import ChannelSidebar from '$lib/components/ChannelSidebar.svelte';
	import ChatView from '$lib/components/ChatView.svelte';
	import MemberSidebar from '$lib/components/MemberSidebar.svelte';
	import ScreenShareViewer from '$lib/components/ScreenShareViewer.svelte';

	const serverId = $derived(page.params.serverId ?? '');
	const channelId = $derived(page.params.channelId ?? '');

	let channels = $state<Channel[]>([]);
	let members = $state<ServerMember[]>([]);
	let serverName = $state('');
	let server = $state<Server | undefined>(undefined);
	let currentUser = $state<User | null>(null);
	let unreadCounts = $state<Record<string, number>>({});
	let showMembers = $state(true);
	let sharedWs = $state<WebSocket | undefined>(undefined);

	// Shared WebSocket for voice and sidebar features. It is replaced by a new
	// connection whenever it drops, and everything that takes `ws` follows.
	$effect(() => {
		let conn: WebSocket | undefined;
		const stop = keepWSConnection((next) => {
			conn = next;
			sharedWs = next;
		});
		return () => {
			if (conn && getVoiceChannelId() && conn.readyState === WebSocket.OPEN) {
				leaveVoice(conn);
			}
			sharedWs = undefined;
			stop();
		};
	});

	const currentUserId = $derived(currentUser?.id ?? '');
	const isOwner = $derived(!!server && currentUserId === server.owner_id);
	const currentChannel = $derived(channels.find(c => c.id === channelId));
	const channelName = $derived(currentChannel?.name ?? 'unknown');

	$effect(() => {
		fetchMe().then(u => { currentUser = u; }).catch(() => {});
	});

	$effect(() => {
		const sid = serverId;
		if (!sid) return;

		(async () => {
			try {
				const [srv, chans, mems, counts] = await Promise.all([
					getServer(sid),
					listChannels(sid),
					listMembers(sid),
					getUnreadCounts(sid)
				]);
				server = srv;
				serverName = srv.name;
				channels = chans;
				members = mems;
				unreadCounts = counts;
			} catch (e) {
				console.error('Failed to load server data:', e);
			}
		})();
	});

	// Mark channel as read when switching channels
	$effect(() => {
		const cid = channelId;
		if (!cid) return;
		markChannelRead(cid).catch(() => {});
		// Clear this channel's unread count locally for instant feedback
		if (unreadCounts[cid]) {
			const updated = { ...unreadCounts };
			delete updated[cid];
			unreadCounts = updated;
		}
	});

	// Increment unread counts when WS messages arrive for other channels
	$effect(() => {
		const cid = channelId;
		return subscribeUnread((msgChannelId: string) => {
			if (msgChannelId === cid) return;
			unreadCounts = {
				...unreadCounts,
				[msgChannelId]: (unreadCounts[msgChannelId] ?? 0) + 1
			};
		});
	});

	// Update member sidebar when a new user joins this server
	$effect(() => {
		const sid = serverId;
		return subscribeMemberJoined((event) => {
			if (event.server_id !== sid) return;
			const alreadyExists = members.some(m => m.user_id === event.member.user_id);
			if (alreadyExists) return;
			members = [...members, {
				user_id: event.member.user_id,
				server_id: event.server_id,
				nickname: null,
				joined_at: new Date().toISOString(),
				username: event.member.username,
				display_name: event.member.display_name,
				avatar_url: event.member.avatar_url,
			}];
		});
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
	const showScreenViewer = $derived(screenShareChannelId !== null && hasRemoteScreen);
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
	ws={sharedWs}
/>

<div class="chat-area">
	{#if showScreenViewer && screenShareChannelId}
		<ScreenShareViewer channelId={screenShareChannelId} />
	{/if}
	{#if channelId}
		<ChatView {channelId} {channelName} onToggleMembers={toggleMembers} ws={sharedWs} />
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
</style>
