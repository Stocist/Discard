import { displayOptions, selectShareAudio, StreamPlayback, type ShareAudio } from './streamAudio';
import { applyScreenQuality, screenConstraints, type ShareResolution, type StreamMode } from './streamQuality';
import { rememberCall, type RejoinHint } from './sessions';

// Voice channel state management.
// Uses callback pattern (same as presence in ws.ts) since $state() doesn't work in .ts files.

export interface VoiceParticipant {
	user_id: string;
	username?: string;
	avatar_path?: string | null;
	muted: boolean;
	deafened: boolean;
	speaking: boolean;
	screen_sharing: boolean;
	screen_audio: boolean;
	camera_on: boolean;
}

// Module state (plain variables, NOT $state)
// A fresh identity for each join. Keep it in this tab only, across socket
// reconnects but never across a leave, reload or switch to another device.
interface Call {
	ref?: string;
	userId: string;
	serverId: string;
	channelName: string;
	returnPath: string;
	id: string;
	socket: WebSocket;
	offerId: number;
	cameraReadyAt?: number;
	answer?: RTCSessionDescriptionInit;
	candidates: RTCIceCandidateInit[];
}

let call: Call | null = null;
let pendingLeave: string | undefined;
let currentChannelId: string | null = null;
// Keep the manual choice separate. Deafen imposes a temporary mic mute.
let muted = false;
let deafened = false;
let participants: Map<string, VoiceParticipant[]> = new Map();
let pc: RTCPeerConnection | null = null;
let localStream: MediaStream | null = null;
let listeners = new Set<() => void>();
let speakingInterval: ReturnType<typeof setInterval> | null = null;
let audioContext: AudioContext | null = null;
let analyser: AnalyserNode | null = null;

// Screen share state
let screenStream: MediaStream | null = null;
let screenSharing = false;
let pickingScreen = false;
let stopAudioWatch: (() => void) | undefined;
let shareOptions: { resolution: ShareResolution; mode: StreamMode; audio: ShareAudio } | null = null;
export const streamPlayback = new StreamPlayback(notifyScreenShare);
let screenSharerUserId: string | null = null;
let screenSharerUsername: string | null = null;
let screenShareChannelId: string | null = null;
let screenShareListeners = new Set<() => void>();
let remoteScreenStream: MediaStream | null = null;
// Screen video tracks received on this connection, keyed by the user who sends
// them. The browser hands a track over once, when it is first negotiated, and
// the same track then carries every share that user starts. So the tracks are
// kept for as long as the connection lives, and remoteScreenStream is pointed
// at whichever one belongs to the person sharing right now.
const remoteScreenVideoTracks = new Map<string, MediaStreamTrack>();

// Camera state
let cameraStream: MediaStream | null = null;
let cameraOn = false;
let cameraParticipants: Map<string, MediaStream> = new Map(); // remote camera streams keyed by user ID
let cameraListeners = new Set<() => void>();

// Pre-allocated transceiver MIDs (set from initial voice_offer, stable for PC lifetime)
let micMid: string | null = null;
let cameraMid: string | null = null;
let screenVideoMid: string | null = null;
let screenAudioMid: string | null = null;

// Error state — surfaced to UI
let lastError: string | null = null;
let errorListeners = new Set<(msg: string | null) => void>();

// Local speaking state (direct, no server round-trip)
let selfSpeaking = false;

function notify() {
	for (const fn of listeners) fn();
}

function setError(msg: string | null) {
	lastError = msg;
	for (const fn of errorListeners) fn(msg);
	if (msg) console.error('[voice]', msg);
}

export function getVoiceError(): string | null {
	return lastError;
}

export function subscribeVoiceError(fn: (msg: string | null) => void): () => void {
	errorListeners.add(fn);
	return () => errorListeners.delete(fn);
}

function sendVoice(type: string, fields: Record<string, unknown> = {}) {
	if (call?.socket.readyState === WebSocket.OPEN) {
		call.socket.send(JSON.stringify({ type, channel_id: currentChannelId, call_id: call.id, ...fields }));
	}
}

// The media connection outlives its signalling socket. The server replays
// any unanswered offer once the new socket claims this particular call.
export function resumeVoice(ws: WebSocket) {
	// Leaving while offline must not resume the previous connection. The
	// server checks the old reference so this cannot end a newer call.
	if (pendingLeave) {
		ws.send(JSON.stringify({ type: 'session_end_voice', replace_ref: pendingLeave }));
		pendingLeave = undefined;
	}
	if (!call || call.socket === ws) return;
	call.socket = ws;
	sendVoice('voice_resume');
}

export function joinVoice(
	ws: WebSocket,
	channelId: string,
	options: { userId: string; serverId: string; channelName: string; replaceRef?: string; restore?: RejoinHint }
): void {
	setError(null);

	// Check secure context (getUserMedia requires localhost or HTTPS)
	if (typeof window !== 'undefined' && !window.isSecureContext) {
		setError('Mic access requires HTTPS or localhost. Current page is not a secure context.');
		return;
	}
	if (typeof navigator === 'undefined' || !navigator.mediaDevices) {
		setError('navigator.mediaDevices not available — are you on HTTPS or localhost?');
		return;
	}

	if (currentChannelId === channelId) return;
	if (ws.readyState !== WebSocket.OPEN) {
		setError('Reconnecting. Try joining again in a moment.');
		return;
	}
	if (currentChannelId) leaveVoice();
	const { userId, serverId, channelName, restore, replaceRef } = options;
	call = {
		id: crypto.randomUUID(), socket: ws, offerId: 0, candidates: [],
		userId, serverId, channelName, returnPath: location.pathname.startsWith('/servers/' + serverId + '/') ? location.pathname : '/servers/' + serverId
	};
	window.addEventListener('pagehide', leavePage, { capture: true });
	currentChannelId = channelId;
	muted = restore?.muted ?? false;
	deafened = restore?.deafened ?? false;
	notify();
	sendVoice('voice_join', { replace_ref: replaceRef });
	if (muted) sendVoice('voice_mute', { muted });
	if (deafened) sendVoice('voice_deafen', { deafened });
}

export function getVoiceLocation() {
	if (!call) return null;
	const { serverId, channelName, returnPath } = call;
	return { serverId, channelName, returnPath };
}

export function setCallReference(channelId: string, ref: string) {
	if (call && currentChannelId === channelId) call.ref = ref;
}

function leavePage(event: PageTransitionEvent) {
	// Only a reload of this tab with the same signed-in user may restore
	// voice. A new call always starts with camera and screen capture off.
	if (!event.persisted && call && currentChannelId && localStream) {
		rememberCall(call.userId, {
			channelId: currentChannelId, serverId: call.serverId, channelName: call.channelName,
			muted, deafened, ref: call.ref
		});
	}
	leaveVoice();
}

export function leaveVoice(): void {
	if (!call) return;
	if (call.socket.readyState !== WebSocket.OPEN) pendingLeave = call.ref;
	if (screenSharing) sendVoice('screen_share_stop');
	sendVoice('voice_leave');
	cleanupVoiceOnDisconnect();
}

function syncVoiceAudio() {
	localStream?.getAudioTracks().forEach(t => { t.enabled = !isMuted(); });
	document.querySelectorAll<HTMLAudioElement>('audio[data-voice-remote]').forEach(el => {
		el.muted = deafened;
	});
	if (isMuted() && selfSpeaking) {
		selfSpeaking = false;
		sendVoice('voice_speaking', { speaking: false });
	}
	notify();
}

export function toggleMute(): void {
	if (deafened) {
		// Explicitly unmuting the microphone also exits Deafen.
		muted = false;
		deafened = false;
		sendVoice('voice_mute', { muted });
		sendVoice('voice_deafen', { deafened });
	} else {
		muted = !muted;
		sendVoice('voice_mute', { muted });
	}
	syncVoiceAudio();
}

export function toggleDeafen(): void {
	deafened = !deafened;
	sendVoice('voice_deafen', { deafened });
	syncVoiceAudio();
}

export function isVoiceConnected(): boolean {
	return pc?.connectionState === 'connected';
}

export function getVoiceChannelId(): string | null {
	return currentChannelId;
}

export function isMuted(): boolean {
	return muted || deafened;
}

export function isDeafened(): boolean {
	return deafened;
}

export function isSelfSpeaking(): boolean {
	return selfSpeaking;
}

export function getParticipants(channelId: string): VoiceParticipant[] {
	return participants.get(channelId) ?? [];
}

export function getAllVoiceParticipants(): Map<string, VoiceParticipant[]> {
	return participants;
}

export function subscribeVoice(fn: () => void): () => void {
	listeners.add(fn);
	return () => listeners.delete(fn);
}

// Screen share state accessors
function notifyScreenShare() {
	for (const fn of screenShareListeners) fn();
}

// Points remoteScreenStream at the current sharer's video, or at nothing.
function updateRemoteScreenStream() {
	const track = screenSharerUserId ? remoteScreenVideoTracks.get(screenSharerUserId) : undefined;
	if (!track) {
		remoteScreenStream = null;
		return;
	}
	if (remoteScreenStream?.getVideoTracks()[0] === track) return;
	remoteScreenStream = new MediaStream([track]);
}

// Someone who joins while a share is running never saw its "started" event,
// so the sharer is also read from the participant list of the joined channel.
function adoptScreenSharerFromParticipants() {
	if (!currentChannelId) return;
	const sharer = participants.get(currentChannelId)?.find((p) => p.screen_sharing);
	if (!sharer) {
		if (screenShareChannelId === currentChannelId) handleScreenShareStopped();
		return;
	}
	const withAudio = !!sharer.screen_audio;
	if (screenSharerUserId === sharer.user_id && screenShareChannelId === currentChannelId &&
		streamPlayback.state.available === withAudio) return;
	streamPlayback.select(withAudio ? sharer.user_id : null);
	screenSharerUserId = sharer.user_id;
	screenSharerUsername = sharer.username ?? null;
	screenShareChannelId = currentChannelId;
	updateRemoteScreenStream();
	notifyScreenShare();
}

export function subscribeScreenShare(fn: () => void): () => void {
	screenShareListeners.add(fn);
	return () => screenShareListeners.delete(fn);
}

export function isScreenSharing(): boolean {
	return screenSharing;
}

export function getScreenSharerUserId(): string | null {
	return screenSharerUserId;
}

export function getScreenSharerUsername(): string | null {
	return screenSharerUsername;
}

export function getScreenShareChannelId(): string | null {
	return screenShareChannelId;
}

export function getRemoteScreenStream(): MediaStream | null {
	return remoteScreenStream;
}

// Camera state accessors
function notifyCamera() {
	for (const fn of cameraListeners) fn();
}

export function subscribeCameraState(fn: () => void): () => void {
	cameraListeners.add(fn);
	return () => cameraListeners.delete(fn);
}

export function isCameraOn(): boolean {
	return cameraOn;
}

export function getCameraParticipants(): Map<string, MediaStream> {
	return cameraParticipants;
}

export function getLocalCameraStream(): MediaStream | null {
	return cameraStream;
}

export async function startCamera(): Promise<void> {
	if (!currentChannelId || !pc) {
		setError('Must be in a voice channel to use camera');
		return;
	}
	if (cameraStream) return;
	const connection = pc;

	try {
		const stream = await navigator.mediaDevices.getUserMedia({
			video: { width: { ideal: 640 }, height: { ideal: 480 } },
			audio: false
		});

		if (pc !== connection || cameraStream) {
			stream.getTracks().forEach(t => t.stop());
			return;
		}
		cameraStream = stream;

		// A WebKit receiver can stay muted when video starts immediately
		// after joining, while its new receiving transceiver is settling.
		// Capture stays in the click gesture. Only hold the first frames
		// during this short interval, never during normal camera toggles.
		const remaining = (call?.cameraReadyAt ?? 0) - performance.now();
		if (remaining > 0) await new Promise(resolve => setTimeout(resolve, remaining));
		if (pc !== connection || cameraStream !== stream) return;

		// Attach camera track to pre-allocated transceiver via replaceTrack (no renegotiation)
		const videoTrack = cameraStream.getVideoTracks()[0];
		const tr = connection.getTransceivers().find(t => t.mid === cameraMid);
		if (!videoTrack || videoTrack.readyState !== 'live' || !tr) throw new Error('Camera sender unavailable');
		await tr.sender.replaceTrack(videoTrack);
		if (connection !== pc) return;
		videoTrack.addEventListener('ended', () => {
			if (cameraStream === stream) stopCamera();
		}, { once: true });
		cameraOn = true;
		sendVoice('voice_camera_start');
		notify();
		notifyCamera();
	} catch (e) {
		if (connection !== pc) return;
		cameraStream?.getTracks().forEach(t => t.stop());
		cameraStream = null;
		if (e instanceof DOMException && e.name === 'NotAllowedError') {
			return;
		}
		const msg = e instanceof Error ? e.message : String(e);
		setError('Camera failed: ' + msg);
	}
}

export function stopCamera(): void {
	if (!cameraOn) return;

	// Detach camera track from pre-allocated transceiver (no renegotiation)
	if (pc && cameraMid) {
		const tr = pc.getTransceivers().find(t => t.mid === cameraMid);
		if (tr) {
			tr.sender.replaceTrack(null);
		}
	}

	if (cameraStream) {
		cameraStream.getTracks().forEach(t => t.stop());
		cameraStream = null;
	}

	cameraOn = false;
	if (currentChannelId) {
		sendVoice('voice_camera_stop');
	}
	notify();
	notifyCamera();
}

export function currentShareOptions() {
	return shareOptions;
}

export function isPickingScreen() {
	return pickingScreen;
}

export function localShareAudio() {
	const track = screenStream?.getAudioTracks()[0];
	if (!track || track.readyState !== 'live') return 'none';
	if (!track.enabled) return 'muted';
	return track.muted ? 'paused' : 'live';
}

function sendShareAudioStatus() {
	if (!screenSharing) return;
	sendVoice('screen_share_audio', { has_audio: localShareAudio() === 'live' });
	notifyScreenShare();
}

export function toggleShareAudio() {
	const audio = screenStream?.getAudioTracks()[0];
	if (!audio || audio.readyState !== 'live') return;
	audio.enabled = !audio.enabled;
	sendShareAudioStatus();
}

export async function startScreenShare(resolution: ShareResolution, mode: StreamMode, audio: ShareAudio): Promise<void> {
	if (!currentChannelId || !pc) {
		setError('Must be in a voice channel to share screen');
		return;
	}
	if (screenStream || pickingScreen) return;
	if (!navigator.mediaDevices?.getDisplayMedia) {
		setError('Screen sharing is not supported on this device');
		return;
	}
	const connection = pc;
	pickingScreen = true;
	notifyScreenShare();
	setError(null);

	try {
		const stream = await navigator.mediaDevices.getDisplayMedia(displayOptions(screenConstraints(resolution, mode), audio));
		if (pc !== connection || screenStream) {
			stream.getTracks().forEach(t => t.stop());
			return;
		}
		screenStream = stream;
		shareOptions = { resolution, mode, audio };
		const active = () => pc === connection && screenStream === stream;
		const videoTrack = stream.getVideoTracks()[0];
		const audioTrack = selectShareAudio(stream, audio);
		const videoSender = connection.getTransceivers().find(t => t.mid === screenVideoMid)?.sender;
		if (!videoTrack || videoTrack.readyState !== 'live' || !videoSender) throw new Error('Screen video unavailable');
		videoTrack.addEventListener('ended', () => {
			if (active()) stopScreenShare();
		}, { once: true });
		await videoSender.replaceTrack(videoTrack);
		if (!active()) return;
		await applyScreenQuality(videoSender, videoTrack, resolution, mode);
		if (!active()) return;

		if (audioTrack) {
			const audioSender = connection.getTransceivers().find(t => t.mid === screenAudioMid)?.sender;
			try {
				if (!audioSender) throw new Error('No screen audio sender');
				await audioSender.replaceTrack(audioTrack);
			} catch {
				// A missing or rejected audio track should not stop video.
				audioTrack.stop();
				stream.removeTrack(audioTrack);
			}
			if (!active()) return;
			if (audioSender && stream.getAudioTracks().includes(audioTrack)) {
				const ended = () => {
					if (!active() || !stream.getAudioTracks().includes(audioTrack)) return;
					stopAudioWatch?.();
					stream.removeTrack(audioTrack);
					void audioSender.replaceTrack(null).catch(() => {});
					sendShareAudioStatus();
				};
				const update = () => { if (active()) sendShareAudioStatus(); };
				audioTrack.addEventListener('mute', update);
				audioTrack.addEventListener('unmute', update);
				audioTrack.addEventListener('ended', ended);
				// A track can reach ended without firing its ended event. Only
				// watch the active capture, and never send a periodic WS update.
				const timer = setInterval(() => {
					if (audioTrack.readyState === 'ended') ended();
				}, 1000);
				stopAudioWatch = () => {
					clearInterval(timer);
					audioTrack.removeEventListener('mute', update);
					audioTrack.removeEventListener('unmute', update);
					audioTrack.removeEventListener('ended', ended);
					stopAudioWatch = undefined;
				};
			}
		}

		// Some browsers interrupt getUserMedia when getDisplayMedia is called.
		// Re-check mic track is still live; re-acquire if needed.
		if (localStream && active()) {
			const micTrack = localStream.getAudioTracks()[0];
			if (!micTrack || micTrack.readyState === 'ended') {
				try {
					const newStream = await navigator.mediaDevices.getUserMedia({
						audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true }
					});
					if (pc !== connection) {
						newStream.getTracks().forEach(t => t.stop());
						return;
					}
					localStream = newStream;
					const newTrack = newStream.getAudioTracks()[0];
					if (newTrack) {
						newTrack.enabled = !isMuted();
						// Re-attach mic to its pre-allocated transceiver
						if (micMid) {
							const micTr = connection.getTransceivers().find(t => t.mid === micMid);
							if (micTr) {
								await micTr.sender.replaceTrack(newTrack);
							}
						}
					}
				} catch (_) { /* mic re-acquire failed, voice will be muted */ }
			}
		}

		if (!active()) return;
		screenSharing = true;
		sendVoice('screen_share_start', { has_audio: localShareAudio() === 'live' });
		notify();
		notifyScreenShare();
	} catch (e) {
		if (connection !== pc) return;
		stopScreenShare();
		// User cancelled the picker — not an error
		if (e instanceof DOMException && e.name === 'NotAllowedError') {
			return;
		}
		const msg = e instanceof Error ? e.message : String(e);
		setError('Screen share failed: ' + msg);
	} finally {
		if (connection === pc) {
			pickingScreen = false;
			notifyScreenShare();
		}
	}
}

export function stopScreenShare(): void {
	if (!screenStream) return;
	const announced = screenSharing;
	stopAudioWatch?.();
	shareOptions = null;

	// Detach screen tracks from pre-allocated transceivers (no renegotiation)
	if (pc) {
		if (screenVideoMid) {
			const tr = pc.getTransceivers().find(t => t.mid === screenVideoMid);
			if (tr) void tr.sender.replaceTrack(null).catch(() => {});
		}
		if (screenAudioMid) {
			const tr = pc.getTransceivers().find(t => t.mid === screenAudioMid);
			if (tr) void tr.sender.replaceTrack(null).catch(() => {});
		}
	}

	if (screenStream) {
		screenStream.getTracks().forEach(t => t.stop());
		screenStream = null;
	}

	screenSharing = false;
	if (announced && currentChannelId) {
		sendVoice('screen_share_stop');
	}
	notify();
	notifyScreenShare();
}

// Also used when another device takes over. Never send a leave for that call.
function cleanupVoiceOnDisconnect(): void {
	window.removeEventListener('pagehide', leavePage, { capture: true });
	stopAudioWatch?.();
	call = null;
	selfSpeaking = false;
	micMid = cameraMid = screenVideoMid = screenAudioMid = null;
	stopSpeakingDetection();
	if (screenStream) {
		screenStream.getTracks().forEach(t => t.stop());
		screenStream = null;
	}
	screenSharing = false;
	pickingScreen = false;
	shareOptions = null;
	if (cameraStream) {
		cameraStream.getTracks().forEach(t => t.stop());
		cameraStream = null;
	}
	cameraOn = false;
	cameraParticipants.clear();
	if (pc) {
		pc.close();
		pc = null;
	}
	if (localStream) {
		localStream.getTracks().forEach(t => t.stop());
		localStream = null;
	}
	// Remove all remote audio/video elements
	document.querySelectorAll('audio[data-voice-remote]').forEach(el => el.remove());
	streamPlayback.reset();
	remoteScreenVideoTracks.clear();
	remoteScreenStream = null;
	screenSharerUserId = null;
	screenSharerUsername = null;
	screenShareChannelId = null;
	if (currentChannelId) {
		currentChannelId = null;
		muted = false;
		deafened = false;
		notify();
		notifyScreenShare();
		notifyCamera();
	}
}

// Called from ws.ts for all voice_* and screen_share_* messages
export function handleVoiceMessage(ws: WebSocket, data: Record<string, unknown>): 'replaced' | 'not_found' | undefined {
	switch (data.type) {
		case 'voice_offer':
		case 'voice_ice_candidate':
		case 'voice_ended':
		case 'voice_resumed':
		case 'screen_share_denied':
			if (!call || ws !== call.socket || data.channel_id !== currentChannelId || data.call_id !== call.id) return;
			if (data.type === 'voice_offer') {
				void handleOffer(call, data);
			} else if (data.type === 'voice_ice_candidate' && data.candidate) {
				const candidate = data.candidate as RTCIceCandidateInit;
				if (pc?.remoteDescription) addCandidate(pc, candidate);
				else call.candidates.push(candidate);
			} else if (data.type === 'voice_ended') {
				cleanupVoiceOnDisconnect();
				// The live roster identifies an active call on another device.
				// A permanent takeover warning would outlive that call.
				if (data.reason === 'replaced' || data.reason === 'access_revoked') setError(null);
				else if (data.reason === 'call_changed') setError('The active call changed. Select the voice channel again.');
				else if (data.reason === 'ended_remotely') setError('Voice disconnected from another session.');
				else if (data.reason === 'join_failed') setError('Unable to join this voice channel.');
				else setError('Voice connection lost. Rejoin to reconnect.');
				return data.reason === 'replaced' || data.reason === 'not_found' ? data.reason : undefined;
			} else if (data.type === 'screen_share_denied') {
				stopScreenShare();
				setError('Someone else is already sharing their screen.');
			} else if (data.type === 'voice_resumed') {
				// Controls may have changed while offline.
				sendVoice('voice_mute', { muted });
				sendVoice('voice_deafen', { deafened });
				sendVoice('voice_speaking', { speaking: selfSpeaking });
				sendVoice(cameraOn ? 'voice_camera_start' : 'voice_camera_stop');
				if (screenSharing) sendVoice('screen_share_start', { has_audio: localShareAudio() === 'live' });
				else sendVoice('screen_share_stop');
			}
			break;
		case 'voice_state':
			handleState(data);
			break;
		case 'voice_state_all':
			handleStateAll(data);
			break;
		case 'voice_speaking':
			handleSpeaking(data);
			break;
		case 'screen_share_started':
			if (data.channel_id === currentChannelId) handleScreenShareStarted(data);
			break;
		case 'screen_share_stopped':
			if (data.channel_id === screenShareChannelId && data.user_id === screenSharerUserId) handleScreenShareStopped();
			break;
	}
}

// Client-side speaking detection using AudioContext analyser on the local mic.
function startSpeakingDetection(stream: MediaStream) {
	stopSpeakingDetection();
	audioContext = new AudioContext();
	const source = audioContext.createMediaStreamSource(stream);
	analyser = audioContext.createAnalyser();
	analyser.fftSize = 512;
	analyser.smoothingTimeConstant = 0.4;
	source.connect(analyser);

	const dataArray = new Uint8Array(analyser.frequencyBinCount);
	let wasSpeaking = false;
	let silenceFrames = 0;
	const SPEAK_THRESHOLD = 15; // RMS amplitude threshold
	const SILENCE_FRAMES_NEEDED = 6; // ~300ms at 50ms interval

	speakingInterval = setInterval(() => {
		if (!analyser || isMuted()) {
			if (wasSpeaking) {
				wasSpeaking = false;
				selfSpeaking = false;
				notify();
				sendVoice('voice_speaking', { speaking: false });
			}
			return;
		}
		analyser.getByteTimeDomainData(dataArray);
		// Calculate RMS
		let sum = 0;
		for (let i = 0; i < dataArray.length; i++) {
			const v = (dataArray[i] - 128) / 128;
			sum += v * v;
		}
		const rms = Math.sqrt(sum / dataArray.length) * 100;

		if (rms > SPEAK_THRESHOLD) {
			silenceFrames = 0;
			if (!wasSpeaking) {
				wasSpeaking = true;
				selfSpeaking = true;
				notify();
				sendVoice('voice_speaking', { speaking: true });
			}
		} else {
			silenceFrames++;
			if (wasSpeaking && silenceFrames >= SILENCE_FRAMES_NEEDED) {
				wasSpeaking = false;
				selfSpeaking = false;
				notify();
				sendVoice('voice_speaking', { speaking: false });
			}
		}
	}, 50);
}

async function fetchTurnCredentials(): Promise<RTCIceServer | null> {
	try {
		const res = await fetch('/api/turn/credentials');
		if (!res.ok) return null;
		const data = await res.json();
		return { urls: data.urls, username: data.username, credential: data.credential };
	} catch {
		return null;
	}
}

function stopSpeakingDetection() {
	if (speakingInterval) {
		clearInterval(speakingInterval);
		speakingInterval = null;
	}
	if (audioContext) {
		audioContext.close().catch(() => {});
		audioContext = null;
		analyser = null;
	}
}

function addCandidate(connection: RTCPeerConnection, candidate: RTCIceCandidateInit) {
	connection.addIceCandidate(candidate).catch(e => console.warn('Failed to add ICE candidate:', e));
}

function attachPeerHandlers(connection: RTCPeerConnection) {
	connection.onconnectionstatechange = () => {
		if (pc !== connection) return;
		if (connection.connectionState === 'connected' && call) {
			call.cameraReadyAt ??= performance.now() + 1250;
		}
		if (connection.connectionState === 'failed') {
			leaveVoice();
			setError('Voice connection lost. Rejoin to reconnect.');
			return;
		}
		notify();
	};

	connection.onicecandidate = (event) => {
		if (connection === pc && event.candidate) {
			sendVoice('voice_ice_candidate', { candidate: event.candidate.toJSON() });
		}
	};

	connection.ontrack = (event) => {
		if (connection !== pc) return;
		const stream = event.streams[0] ?? new MediaStream([event.track]);
		const trackId = event.track.id;
		const streamId = stream.id;
		console.log('[voice] ontrack: track kind=%s, stream id=%s, track id=%s', event.track.kind, streamId, trackId);

		// Camera tracks have stream ID starting with "camera-"
		if (streamId.startsWith('camera-')) {
			if (event.track.kind === 'video') {
				// A returning participant gets a new receiver. The previous
				// receiver can stay live but inactive indefinitely. A video
				// element can keep displaying that first, now blank, track.
				const cameraUserId = streamId.slice('camera-'.length);
				const current = new MediaStream([event.track]);
				cameraParticipants.set(cameraUserId, current);
				event.track.addEventListener('ended', () => {
					if (cameraParticipants.get(cameraUserId) !== current) return;
					cameraParticipants.delete(cameraUserId);
					notifyCamera();
				}, { once: true });
				notifyCamera();
			}
			return;
		}

		// Screen share tracks have stream ID starting with "screen-"
		if (streamId.startsWith('screen-')) {
			if (event.track.kind === 'video') {
				// Stream ID is "screen-{userId}": remember whose screen this track carries.
				const screenUserId = streamId.slice(7); // "screen-".length = 7
				remoteScreenVideoTracks.set(screenUserId, event.track);
				event.track.addEventListener('ended', () => {
					if (remoteScreenVideoTracks.get(screenUserId) === event.track) {
						remoteScreenVideoTracks.delete(screenUserId);
					}
					updateRemoteScreenStream();
					notifyScreenShare();
				});
				updateRemoteScreenStream();
				notifyScreenShare();
			} else if (event.track.kind === 'audio') {
				streamPlayback.attach(streamId.slice('screen-'.length), event.track);
			}
			return;
		}

		// Regular voice audio track
		// Deduplicate: if we already have an audio element for this stream, skip
		const existing = document.querySelector<HTMLAudioElement>(`audio[data-voice-stream="${streamId}"]`);
		if (existing?.srcObject === stream) return;
		existing?.remove();

		const audio = document.createElement('audio');
		audio.setAttribute('data-voice-remote', 'true');
		audio.setAttribute('data-voice-stream', streamId);
		audio.autoplay = true;
		audio.srcObject = stream;
		if (deafened) audio.muted = true;
		document.body.appendChild(audio);
		audio.play().catch(() => {});
	};
}

// Apply an offer once, even if the socket drops while waiting for permission
// or after sending the answer. A replay needs the same answer, not a second
// microphone or a new PeerConnection.
async function handleOffer(active: Call, data: Record<string, unknown>) {
	const offerId = data.offer_id as number;
	if (!Number.isSafeInteger(offerId) || offerId < active.offerId) return;
	if (offerId === active.offerId) {
		if (active.answer) sendVoice('voice_answer', { offer_id: offerId, sdp: pc?.localDescription ?? active.answer });
		return;
	}
	active.offerId = offerId;
	active.answer = undefined;

	try {
		const initial = !pc;
		if (!pc) {
			const iceServers: RTCIceServer[] = [{ urls: 'stun:stun.l.google.com:19302' }];
			const turnCreds = await fetchTurnCredentials();
			if (call !== active) return;
			if (turnCreds) iceServers.push(turnCreds);
			pc = new RTCPeerConnection({ iceServers });
			attachPeerHandlers(pc);
		}

		const connection = pc;
		await connection.setRemoteDescription(data.sdp as RTCSessionDescriptionInit);
		if (call !== active) return;
		for (const candidate of active.candidates.splice(0)) addCandidate(connection, candidate);

		if (initial) {
			const mids = data.transceiver_mids as Record<string, string>;
			micMid = mids.mic_audio;
			cameraMid = mids.camera_video;
			screenVideoMid = mids.screen_video;
			screenAudioMid = mids.screen_audio;
		}

		// replaceTrack does not set direction. Keep all four senders ready on
		// every answer, including when a later participant joins or leaves.
		const transceivers = connection.getTransceivers();
		for (const mid of [micMid, cameraMid, screenVideoMid, screenAudioMid]) {
			const tr = transceivers.find(t => t.mid === mid);
			if (tr && tr.direction !== 'sendonly') tr.direction = 'sendonly';
		}

		if (initial) {
			const mic = transceivers.find(t => t.mid === micMid);
			if (!mic) throw new Error('Missing microphone sender');
			const stream = await navigator.mediaDevices.getUserMedia({
				audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true }
			});
			if (call !== active) {
				stream.getTracks().forEach(t => t.stop());
				return;
			}
			localStream = stream;
			const track = stream.getAudioTracks()[0];
			track.enabled = !isMuted();
			await mic.sender.replaceTrack(track);
		}

		const answer = await connection.createAnswer();
		await connection.setLocalDescription(answer);
		if (call !== active) return;
		active.answer = answer;
		sendVoice('voice_answer', { offer_id: offerId, sdp: answer });
		// A new receiver triggers a fresh offer. Some browsers restore
		// default encoder limits while renegotiating the same sender.
		if (!initial && screenSharing && shareOptions) {
			const sender = connection.getTransceivers().find(t => t.mid === screenVideoMid)?.sender;
			if (sender?.track) void applyScreenQuality(sender, sender.track, shareOptions.resolution, shareOptions.mode);
		}
		if (initial && localStream) {
			try {
				startSpeakingDetection(localStream);
			} catch (error) {
				// A blocked AudioContext affects the speaking indicator only.
				console.warn('[voice] Speaking detection unavailable', error);
			}
		}
	} catch (e) {
		if (call !== active) return;
		leaveVoice();
		setError('Voice connection failed: ' + (e instanceof Error ? e.message : String(e)));
	}
}

function handleState(data: Record<string, unknown>) {
	const channelId = data.channel_id as string;
	const list = data.participants as VoiceParticipant[] | undefined;
	if (channelId && list?.length) {
		participants.set(channelId, list);
	} else if (channelId) {
		participants.delete(channelId);
	}
	adoptScreenSharerFromParticipants();
	notify();
}

function handleStateAll(data: Record<string, unknown>) {
	const channels = data.channels as Record<string, VoiceParticipant[]> | undefined;
	if (!channels) return;
	participants = new Map(Object.entries(channels));
	adoptScreenSharerFromParticipants();
	notify();
}

// Mic test: captures mic, analyses RMS level, loops audio back so user hears themselves.
// Returns a cleanup function that stops everything.
export async function startMicTest(onLevel: (level: number) => void): Promise<() => void> {
	if (!navigator.mediaDevices) {
		throw new Error('Mic not available — requires HTTPS or localhost');
	}
	console.log('[voice] starting mic test...');
	const stream = await navigator.mediaDevices.getUserMedia({
		audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true }
	});
	console.log('[voice] mic test: got audio stream, tracks:', stream.getAudioTracks().length);
	const ctx = new AudioContext();
	const source = ctx.createMediaStreamSource(stream);
	const analyserNode = ctx.createAnalyser();
	analyserNode.fftSize = 512;
	analyserNode.smoothingTimeConstant = 0.4;
	source.connect(analyserNode);
	// Loopback so user hears themselves
	source.connect(ctx.destination);

	const dataArray = new Uint8Array(analyserNode.frequencyBinCount);
	const interval = setInterval(() => {
		analyserNode.getByteTimeDomainData(dataArray);
		let sum = 0;
		for (let i = 0; i < dataArray.length; i++) {
			const v = (dataArray[i] - 128) / 128;
			sum += v * v;
		}
		const rms = Math.sqrt(sum / dataArray.length) * 100;
		onLevel(Math.min(100, rms));
	}, 50);

	return () => {
		clearInterval(interval);
		stream.getTracks().forEach(t => t.stop());
		ctx.close().catch(() => {});
	};
}

function handleScreenShareStarted(data: Record<string, unknown>) {
	screenSharerUserId = data.user_id as string;
	screenSharerUsername = data.username as string;
	screenShareChannelId = data.channel_id as string;
	streamPlayback.select(data.has_audio === true ? screenSharerUserId : null);
	updateRemoteScreenStream();
	notifyScreenShare();
	notify();
}

function handleScreenShareStopped() {
	streamPlayback.select(null);
	screenSharerUserId = null;
	screenSharerUsername = null;
	screenShareChannelId = null;
	// Only the stream on show is dropped. The received tracks and the audio
	// elements playing them stay: the next share arrives on the same tracks,
	// and the browser does not announce them a second time.
	updateRemoteScreenStream();
	notifyScreenShare();
	notify();
}

function handleSpeaking(data: Record<string, unknown>) {
	const channelId = data.channel_id as string;
	const userId = data.user_id as string;
	const speaking = data.speaking as boolean;
	const list = participants.get(channelId);
	const person = list?.find(p => p.user_id === userId);
	if (!list || !person || person.speaking === speaking || (speaking && person.muted)) return;
	// The roster is plain module state. Replace both the row and the array
	// so Svelte's keyed participant lists observe the transition.
	participants.set(channelId, list.map(p => p === person ? { ...p, speaking } : p));
	notify();
}
