import { createContext } from 'svelte';

export type DeviceKind = 'desktop' | 'phone' | 'tablet';

export interface VoiceOwner {
	manual_mute: boolean;
	deafened: boolean;
	channel_id: string;
	session_id: string;
	device: string;
	ref: string;
}

export interface SessionList {
	self_id: string;
	sessions: { id: string; device: string; kind: DeviceKind }[];
	voice?: VoiceOwner;
}

export interface RejoinHint {
	channelId: string;
	muted: boolean;
	deafened: boolean;
}

export interface ReloadCall extends RejoinHint {
	serverId: string;
	channelName: string;
	ref?: string;
}

export const [getSessionContext, setSessionContext] = createContext<{
	readonly userId: string;
	readonly list: SessionList | undefined;
	readonly reconnecting: boolean;
}>();

// Only transient UI state belongs in sessionStorage. In particular do not
// persist a tab's private instance ID, an active call ID or an offer.
export function putTabValue(key: string, value: string) {
	try {
		if (value) sessionStorage.setItem(key, value);
		else sessionStorage.removeItem(key);
	} catch {
		// Private browsing or storage limits must not block calls or chat.
	}
}

export function getTabValue(key: string): string {
	try {
		return sessionStorage.getItem(key) ?? '';
	} catch {
		return '';
	}
}

const rejoinKey = 'discard:rejoin';

// A reconnect under a different account ends this document's chat session.
// Discard the old account's draft keys without touching other applications.
export function clearTabSession(userId: string) {
	putTabValue(rejoinKey, '');
	try {
		const prefix = 'discard:draft:' + userId + ':';
		for (const key of Object.keys(sessionStorage)) {
			if (key.startsWith(prefix)) sessionStorage.removeItem(key);
		}
	} catch {
		// Reload even if storage became unavailable.
	}
}

export function rememberCall(userId: string, hint: ReloadCall) {
	putTabValue(rejoinKey, JSON.stringify({ ...hint, userId, at: Date.now() }));
}

export function takeReloadHint(userId: string): ReloadCall | undefined {
	const raw = getTabValue(rejoinKey);
	putTabValue(rejoinKey, '');
	const nav = performance.getEntriesByType('navigation')[0] as PerformanceNavigationTiming | undefined;
	if (!raw || nav?.type !== 'reload') return;
	try {
		const saved = JSON.parse(raw);
		if (saved.userId !== userId || typeof saved.serverId !== 'string' || typeof saved.channelName !== 'string' || typeof saved.channelId !== 'string' ||
			!Number.isFinite(saved.at) || Date.now() - saved.at > 120_000) return;
		return { channelId: saved.channelId, channelName: saved.channelName, serverId: saved.serverId, ref: saved.ref, muted: !!saved.muted, deafened: !!saved.deafened };
	} catch {
		return;
	}
}

// Two tabs on the same platform look identical without a short discriminator.
export function sessionLabel(list: SessionList, session: { id: string; device: string }) {
	const duplicate = list.sessions.some(other => other.id !== session.id && other.device === session.device);
	return duplicate ? session.device + ' · ' + session.id.slice(0, 4).toUpperCase() : session.device;
}
