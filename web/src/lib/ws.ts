import { createContext } from 'svelte';
import type { DeviceKind, SessionList } from './sessions';
import { handleVoiceMessage, resumeVoice } from './voice';
import { applyBlockState, isBlockedEither } from './blocks';

// Module-level presence state.
// Use a callback pattern to notify subscribers since $state() only works in .svelte files.
let onlineSet = new Set<string>();
const devices = new Map<string, DeviceKind[]>();

export function onlineDevices(userId: string): DeviceKind[] {
	return onlineSet.has(userId) ? devices.get(userId) ?? [] : [];
}
let listeners = new Set<() => void>();

function notify() {
	for (const fn of listeners) fn();
}

export function subscribePresence(fn: () => void): () => void {
	listeners.add(fn);
	return () => listeners.delete(fn);
}

export function getOnlineUsers(): Set<string> {
	return onlineSet;
}

export function isUserOnline(userId: string): boolean {
	return onlineSet.has(userId);
}

import type { Server, Channel } from './types';

// One socket per signed-in window, even on the welcome screen. Descendants
// read the current connection through the getter whenever it is replaced.
export const [getSocketContext, setSocketContext] = createContext<() => WebSocket | undefined>();

type AppEvent =
	| { type: 'sync' }
	| { type: 'server_create' | 'server_update'; server: Server }
	| { type: 'server_delete'; server_id: string }
	| { type: 'channel_create' | 'channel_update'; channel: Channel }
	| { type: 'channel_delete'; server_id: string; channel_id: string }
	| { type: 'member_joined'; server_id: string }
	| { type: 'member_left'; server_id: string; user_id: string }
	| { type: 'channel_activity' | 'channel_read'; channel_id: string }
	| { type: 'dm_opened' | 'dm_changed' };

const appListeners = new Set<(event: AppEvent) => void>();

export function subscribeAppEvents(fn: (event: AppEvent) => void): () => void {
	appListeners.add(fn);
	return () => appListeners.delete(fn);
}

function dispatch(event: AppEvent) {
	for (const fn of appListeners) fn(event);
}

function handlePresenceMessage(data: { type: string; user_id?: string; status?: string; user_ids?: string[]; devices?: DeviceKind[] | Record<string, DeviceKind[]> }) {
	if (data.type === 'presence_update' && data.user_id && data.status) {
		if (data.status === 'online' && !isBlockedEither(data.user_id)) {
			onlineSet.add(data.user_id);
			devices.set(data.user_id, Array.isArray(data.devices) ? data.devices : []);
		} else {
			onlineSet.delete(data.user_id);
			devices.delete(data.user_id);
		}
		notify();
	} else if (data.type === 'presence_list' && data.user_ids) {
		onlineSet = new Set(data.user_ids.filter((id) => !isBlockedEither(id)));
		devices.clear();
		if (data.devices && !Array.isArray(data.devices)) {
			for (const id of onlineSet) devices.set(id, data.devices[id] ?? []);
		}
		notify();
	}
}

const MAX_DELAY = 10_000;
const HEARTBEAT_INTERVAL = 12_000;
const REPLY_TIMEOUT = 5_000;

// Refresh authoritative state on every connection, including after sleeping
// or returning from the back/forward cache. Events are not replayed by the hub.
export function keepWSConnection(
	expectedUserId: string,
	onIdentityChanged: () => void,
	onConnection: (ws: WebSocket) => void,
	onReconnecting: (pending: boolean) => void,
	onSessions: (list: SessionList) => void,
	onCallEnded: (reason: string) => void
): () => void {
	let stopped = false;
	// A fresh identity per document avoids sharing ownership with a duplicated tab.
	const instanceId = crypto.randomUUID();
	let current: WebSocket;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let delay = 1000;
	let heartbeat: ReturnType<typeof setTimeout> | undefined;
	let waitingForReply = false;
	let syncOnReply = false;
	let identified = false;

	function lost(ws: WebSocket) {
		if (stopped || current !== ws || timer !== undefined) return;
		clearTimeout(heartbeat);
		onReconnecting(true);
		// A change of network may leave the browser in CLOSING for a long
		// time. Schedule a replacement without waiting for its close event.
		timer = setTimeout(connect, delay);
		delay = Math.min(delay * 2, MAX_DELAY);
		ws.close();
	}

	function ping(ws: WebSocket) {
		if (stopped || current !== ws || !identified || waitingForReply || ws.readyState !== WebSocket.OPEN) return;
		clearTimeout(heartbeat);
		waitingForReply = true;
		ws.send(JSON.stringify({ type: 'ping' }));
		heartbeat = setTimeout(() => lost(ws), REPLY_TIMEOUT);
	}

	function sync(ws: WebSocket) {
		ws.send(JSON.stringify({ type: 'presence_request' }));
		ws.send(JSON.stringify({ type: 'voice_state_request' }));
		dispatch({ type: 'sync' });
	}

	function connect() {
		if (stopped) return;
		clearTimeout(timer);
		timer = undefined;
		clearTimeout(heartbeat);
		waitingForReply = false;
		syncOnReply = false;
		identified = false;
		const protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
		const ws = new WebSocket(`${protocol}//${location.host}/api/ws`);
		current = ws;
		heartbeat = setTimeout(() => lost(ws), 10_000);
		ws.addEventListener('open', () => {
			if (stopped || current !== ws || timer !== undefined) return;
			ws.send(JSON.stringify({ type: 'session_hello', instance_id: instanceId, expected_user_id: expectedUserId }));
		});
		ws.addEventListener('close', () => lost(ws));
		ws.addEventListener('message', (event) => {
			if (stopped || current !== ws || timer !== undefined) return;
			let data;
			try {
				data = JSON.parse(event.data);
			} catch {
				return;
			}
			if (data.type === 'identity_changed') {
				suspend();
				onIdentityChanged();
				return;
			}
			// A fresh transport may authenticate as a different Tailscale user.
			// Wait for the server to accept the hello before exposing the socket
			// to chat, replaying a call or consuming account-specific events.
			if (!identified) {
				if (data.type !== 'session_list' || ws.readyState !== WebSocket.OPEN) return;
				identified = true;
				onConnection(ws);
				onReconnecting(false);
				ping(ws);
				resumeVoice(ws);
				sync(ws);
			}
			if (data.type === 'session_list') {
				onSessions(data);
			} else if (data.type === 'pong') {
				if (timer !== undefined || ws.readyState !== WebSocket.OPEN) return;
				waitingForReply = false;
				delay = 1000;
				clearTimeout(heartbeat);
				heartbeat = setTimeout(() => ping(ws), HEARTBEAT_INTERVAL);
				if (syncOnReply) {
					syncOnReply = false;
					ws.send(JSON.stringify({ type: 'session_request' }));
					sync(ws);
				}
			} else if (data.type?.startsWith('voice_') || data.type?.startsWith('screen_share_')) {
				const reason = handleVoiceMessage(ws, data);
				if (reason) onCallEnded(reason);
			} else if (data.type === 'presence_update' || data.type === 'presence_list') {
				handlePresenceMessage(data);
			} else if (data.type === 'block_state' && data.user_id) {
				applyBlockState(data.user_id, !!data.blocked_either, !!data.blocked_by_me);
				if (data.blocked_either) {
					onlineSet.delete(data.user_id);
					notify();
				}
			} else if (['server_create', 'server_delete', 'member_joined', 'member_left'].includes(data.type)) {
				// Membership determines visibility of devices and voice rosters.
				ws.send(JSON.stringify({ type: 'presence_request' }));
				ws.send(JSON.stringify({ type: 'voice_state_request' }));
				dispatch(data);
			} else if (['server_update', 'channel_create', 'channel_update',
				'channel_delete', 'channel_activity', 'channel_read',
				'dm_opened', 'dm_changed'].includes(data.type)) {
				dispatch(data);
			}
		});
	}

	function refresh() {
		if (stopped || document.hidden) return;
		if (current.readyState === WebSocket.OPEN && identified) {
			syncOnReply = true;
			ping(current);
		} else if (current.readyState === WebSocket.CLOSED || current.readyState === WebSocket.CLOSING) connect();
	}

	function suspend() {
		// A cached history entry is not an open chat session. Close its
		// transport without scheduling retries until pageshow.
		stopped = true;
		clearTimeout(timer);
		clearTimeout(heartbeat);
		current.close();
	}

	function restore(event: PageTransitionEvent) {
		if (!event.persisted) return;
		stopped = false;
		connect();
	}

	connect();
	document.addEventListener('visibilitychange', refresh);
	window.addEventListener('online', refresh);
	window.addEventListener('pageshow', restore);
	// The voice pagehide handler sends its leave before this closes the socket.
	window.addEventListener('pagehide', suspend);
	return () => {
		stopped = true;
		clearTimeout(heartbeat);
		clearTimeout(timer);
		document.removeEventListener('visibilitychange', refresh);
		window.removeEventListener('online', refresh);
		window.removeEventListener('pageshow', restore);
		window.removeEventListener('pagehide', suspend);
		current.close();
	};
}

export function subscribe(ws: WebSocket, channelId: string) {
	ws.send(JSON.stringify({ type: 'subscribe', channel_id: channelId }));
}

export function unsubscribe(ws: WebSocket, channelId: string) {
	ws.send(JSON.stringify({ type: 'unsubscribe', channel_id: channelId }));
}

export function sendMessage(ws: WebSocket, channelId: string, content: string) {
	ws.send(JSON.stringify({ type: 'message', channel_id: channelId, content }));
}
