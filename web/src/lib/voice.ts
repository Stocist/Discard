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
	camera_on: boolean;
}

// Module state (plain variables, NOT $state)
let currentChannelId: string | null = null;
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

function wsSend(ws: WebSocket, data: Record<string, unknown>) {
	if (ws.readyState === WebSocket.OPEN) {
		try {
			ws.send(JSON.stringify(data));
		} catch (e) {
			console.warn('[voice] wsSend failed:', e);
		}
	}
}

export function joinVoice(ws: WebSocket, channelId: string): void {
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

	if (currentChannelId) {
		leaveVoice(ws);
	}
	currentChannelId = channelId;
	notify();
	console.log('[voice] joining channel', channelId, 'ws state:', ws.readyState);
	if (ws.readyState === WebSocket.OPEN) {
		wsSend(ws, { type: 'voice_join', channel_id: channelId });
	} else if (ws.readyState === WebSocket.CONNECTING) {
		ws.addEventListener('open', () => {
			if (currentChannelId === channelId) {
				wsSend(ws, { type: 'voice_join', channel_id: channelId });
			}
		}, { once: true });
	} else {
		currentChannelId = null;
		notify();
		setError('Voice connection is unavailable. Reconnect and try again.');
	}
}

export function leaveVoice(ws: WebSocket): void {
	if (!currentChannelId) return;
	// Stop screen share if active
	if (screenSharing) {
		stopScreenShare(ws);
	}
	// Stop camera if active
	if (cameraOn) {
		stopCamera(ws);
	}
	wsSend(ws, { type: 'voice_leave', channel_id: currentChannelId });
	stopSpeakingDetection();
	if (pc) {
		pc.close();
		pc = null;
	}
	if (localStream) {
		localStream.getTracks().forEach(t => t.stop());
		localStream = null;
	}
	// Clean up remote audio/video elements
	document.querySelectorAll('audio[data-voice-remote]').forEach(el => el.remove());
	document.querySelectorAll('audio[data-screen-audio]').forEach(el => el.remove());
	remoteScreenVideoTracks.clear();
	remoteScreenStream = null;
	screenSharerUserId = null;
	screenSharerUsername = null;
	screenShareChannelId = null;
	cameraParticipants.clear();
	micMid = null;
	cameraMid = null;
	screenVideoMid = null;
	screenAudioMid = null;
	currentChannelId = null;
	muted = false;
	deafened = false;
	notify();
	notifyScreenShare();
	notifyCamera();
}

export function toggleMute(ws: WebSocket): void {
	muted = !muted;
	if (localStream) {
		localStream.getAudioTracks().forEach(t => {
			t.enabled = !muted;
		});
	}
	if (currentChannelId) {
		wsSend(ws, { type: 'voice_mute', channel_id: currentChannelId, muted });
	}
	notify();
}

export function toggleDeafen(ws: WebSocket): void {
	deafened = !deafened;
	// Disable all remote audio elements
	document.querySelectorAll<HTMLAudioElement>('audio[data-voice-remote]').forEach(el => {
		el.muted = deafened;
	});
	if (currentChannelId) {
		wsSend(ws, { type: 'voice_deafen', channel_id: currentChannelId, deafened });
	}
	notify();
}

export function getVoiceChannelId(): string | null {
	return currentChannelId;
}

export function isMuted(): boolean {
	return muted;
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
	if (!sharer) return;
	if (screenSharerUserId === sharer.user_id && screenShareChannelId === currentChannelId) return;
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

export async function startCamera(ws: WebSocket): Promise<void> {
	if (!currentChannelId || !pc) {
		setError('Must be in a voice channel to use camera');
		return;
	}
	if (cameraOn) return;

	try {
		cameraStream = await navigator.mediaDevices.getUserMedia({
			video: { width: { ideal: 640 }, height: { ideal: 480 } },
			audio: false
		});

		// Attach camera track to pre-allocated transceiver via replaceTrack (no renegotiation)
		const videoTrack = cameraStream.getVideoTracks()[0];
		if (videoTrack && cameraMid) {
			const tr = pc.getTransceivers().find(t => t.mid === cameraMid);
			if (tr) {
				await tr.sender.replaceTrack(videoTrack);
			}
		}

		cameraOn = true;
		wsSend(ws, { type: 'voice_camera_start', channel_id: currentChannelId });
		notify();
		notifyCamera();
	} catch (e) {
		if (e instanceof DOMException && e.name === 'NotAllowedError') {
			return;
		}
		const msg = e instanceof Error ? e.message : String(e);
		setError('Camera failed: ' + msg);
	}
}

export function stopCamera(ws: WebSocket): void {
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
		wsSend(ws, { type: 'voice_camera_stop', channel_id: currentChannelId });
	}
	notify();
	notifyCamera();
}

export async function startScreenShare(ws: WebSocket, resolution?: string): Promise<void> {
	if (!currentChannelId || !pc) {
		setError('Must be in a voice channel to share screen');
		return;
	}
	if (screenSharing) return;
	if (!navigator.mediaDevices?.getDisplayMedia) {
		setError('Screen sharing is not supported on this device');
		return;
	}

	try {
		let videoConstraints: boolean | MediaTrackConstraints = true;
		if (resolution === '720p') {
			videoConstraints = { height: { ideal: 720 } };
		} else if (resolution === '1080p') {
			videoConstraints = { height: { ideal: 1080 } };
		} else if (resolution === '4k') {
			videoConstraints = { height: { ideal: 2160 } };
		}

		screenStream = await navigator.mediaDevices.getDisplayMedia({
			video: videoConstraints,
			audio: true
		});

		// Attach screen tracks to pre-allocated transceivers via replaceTrack (no renegotiation)
		const videoTrack = screenStream.getVideoTracks()[0];
		if (videoTrack && screenVideoMid) {
			const tr = pc.getTransceivers().find(t => t.mid === screenVideoMid);
			if (tr) {
				await tr.sender.replaceTrack(videoTrack);
			}
		}
		const audioTrack = screenStream.getAudioTracks()[0];
		if (audioTrack && screenAudioMid) {
			const tr = pc.getTransceivers().find(t => t.mid === screenAudioMid);
			if (tr) {
				await tr.sender.replaceTrack(audioTrack);
			}
		}

		// Listen for user stopping share via browser UI
		screenStream.getVideoTracks()[0]?.addEventListener('ended', () => {
			stopScreenShare(ws);
		});

		// Some browsers interrupt getUserMedia when getDisplayMedia is called.
		// Re-check mic track is still live; re-acquire if needed.
		if (localStream && pc) {
			const micTrack = localStream.getAudioTracks()[0];
			if (!micTrack || micTrack.readyState === 'ended') {
				try {
					const newStream = await navigator.mediaDevices.getUserMedia({
						audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true }
					});
					localStream = newStream;
					const newTrack = newStream.getAudioTracks()[0];
					if (newTrack) {
						newTrack.enabled = !muted;
						// Re-attach mic to its pre-allocated transceiver
						if (micMid) {
							const micTr = pc.getTransceivers().find(t => t.mid === micMid);
							if (micTr) {
								await micTr.sender.replaceTrack(newTrack);
							}
						}
					}
				} catch (_) { /* mic re-acquire failed, voice will be muted */ }
			}
		}

		screenSharing = true;
		wsSend(ws, { type: 'screen_share_start', channel_id: currentChannelId });
		notify();
		notifyScreenShare();
	} catch (e) {
		// User cancelled the picker — not an error
		if (e instanceof DOMException && e.name === 'NotAllowedError') {
			return;
		}
		const msg = e instanceof Error ? e.message : String(e);
		setError('Screen share failed: ' + msg);
	}
}

export function stopScreenShare(ws: WebSocket): void {
	if (!screenSharing) return;

	// Detach screen tracks from pre-allocated transceivers (no renegotiation)
	if (pc) {
		if (screenVideoMid) {
			const tr = pc.getTransceivers().find(t => t.mid === screenVideoMid);
			if (tr) tr.sender.replaceTrack(null);
		}
		if (screenAudioMid) {
			const tr = pc.getTransceivers().find(t => t.mid === screenAudioMid);
			if (tr) tr.sender.replaceTrack(null);
		}
	}

	if (screenStream) {
		screenStream.getTracks().forEach(t => t.stop());
		screenStream = null;
	}

	screenSharing = false;
	if (currentChannelId) {
		wsSend(ws, { type: 'screen_share_stop', channel_id: currentChannelId });
	}
	notify();
	notifyScreenShare();
}

// cleanupVoiceOnDisconnect handles ungraceful WS disconnect: cleans up audio elements,
// PeerConnection, and local stream without trying to send WS messages.
export function cleanupVoiceOnDisconnect(): void {
	stopSpeakingDetection();
	if (screenStream) {
		screenStream.getTracks().forEach(t => t.stop());
		screenStream = null;
	}
	screenSharing = false;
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
	document.querySelectorAll('audio[data-screen-audio]').forEach(el => el.remove());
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
export function handleVoiceMessage(ws: WebSocket, data: Record<string, unknown>): void {
	switch (data.type) {
		case 'voice_offer':
			handleOffer(ws, data);
			break;
		case 'voice_ice_candidate':
			handleIceCandidate(data);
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
			handleScreenShareStarted(data);
			break;
		case 'screen_share_stopped':
			handleScreenShareStopped(data);
			break;
	}
}

// Client-side speaking detection using AudioContext analyser on the local mic.
function startSpeakingDetection(ws: WebSocket, stream: MediaStream) {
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
		if (!analyser || muted) {
			if (wasSpeaking) {
				wasSpeaking = false;
				selfSpeaking = false;
				notify();
				wsSend(ws, { type: 'voice_speaking', channel_id: currentChannelId, speaking: false });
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
				wsSend(ws, { type: 'voice_speaking', channel_id: currentChannelId, speaking: true });
			}
		} else {
			silenceFrames++;
			if (wasSpeaking && silenceFrames >= SILENCE_FRAMES_NEEDED) {
				wasSpeaking = false;
				selfSpeaking = false;
				notify();
				wsSend(ws, { type: 'voice_speaking', channel_id: currentChannelId, speaking: false });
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

// Call signalling is for the call this tab joined. The server sends it to every
// connection a user has, so a second tab or device, or a tab that has already
// left, also sees offers and candidates that are not its own. Acting on one
// would open the microphone and answer a call this tab is not in.
function isForThisTabsCall(data: Record<string, unknown>): boolean {
	return currentChannelId !== null && data.channel_id === currentChannelId;
}

async function handleOffer(ws: WebSocket, data: Record<string, unknown>) {
	if (!isForThisTabsCall(data)) return;
	try {
		const isRenegotiation = pc !== null && pc.connectionState !== 'closed';
		console.log('[voice] handleOffer:', isRenegotiation ? 'renegotiation' : 'initial', 'pc state:', pc?.connectionState ?? 'null');

		if (isRenegotiation) {
			// Renegotiation: reuse existing PC — just update SDP and answer.
			// Camera/screen tracks are managed purely by startCamera/startScreenShare via replaceTrack.
			try {
				console.log('[voice] renegotiation: setting remote description, signalingState=', pc!.signalingState);
				await pc!.setRemoteDescription(new RTCSessionDescription(data.sdp as RTCSessionDescriptionInit));
				console.log('[voice] renegotiation: creating answer');
				const answer = await pc!.createAnswer();
				console.log('[voice] renegotiation: setting local description');
				await pc!.setLocalDescription(answer);
				wsSend(ws, { type: 'voice_answer', channel_id: currentChannelId, sdp: answer });
				console.log('[voice] renegotiation answer sent, SDP len=', answer.sdp?.length);
			} catch (reErr) {
				console.error('[voice] renegotiation FAILED:', reErr);
			}
			return;
		}

		// Initial offer: create new PeerConnection
		stopSpeakingDetection();
		if (pc) {
			pc.close();
		}
		// Clean up any existing remote audio elements
		document.querySelectorAll('audio[data-voice-remote]').forEach(el => el.remove());

		const iceServers: RTCIceServer[] = [{ urls: 'stun:stun.l.google.com:19302' }];
		const turnCreds = await fetchTurnCredentials();
		if (turnCreds) iceServers.push(turnCreds);

		pc = new RTCPeerConnection({ iceServers });

		pc.onicecandidate = (event) => {
			if (event.candidate && currentChannelId) {
				wsSend(ws, {
					type: 'voice_ice_candidate',
					channel_id: currentChannelId,
					candidate: event.candidate.toJSON()
				});
			}
		};

		pc.oniceconnectionstatechange = () => {
			console.log('[voice] ICE connection state:', pc?.iceConnectionState);
		};

		pc.ontrack = (event) => {
			const stream = event.streams[0] ?? new MediaStream([event.track]);
			const trackId = event.track.id;
			const streamId = stream.id;
			console.log('[voice] ontrack: track kind=%s, stream id=%s, track id=%s', event.track.kind, streamId, trackId);

			// Camera tracks have stream ID starting with "camera-"
			if (streamId.startsWith('camera-')) {
				if (event.track.kind === 'video') {
					// Extract user ID from stream ID: "camera-{userId}"
					const cameraUserId = streamId.slice(7); // "camera-".length = 7
					let cameraStream = cameraParticipants.get(cameraUserId);
					if (!cameraStream) {
						cameraStream = new MediaStream();
						cameraParticipants.set(cameraUserId, cameraStream);
					}
					cameraStream.addTrack(event.track);
					event.track.addEventListener('ended', () => {
						const s = cameraParticipants.get(cameraUserId);
						if (s) {
							s.removeTrack(event.track);
							if (s.getTracks().length === 0) {
								cameraParticipants.delete(cameraUserId);
							}
						}
						notifyCamera();
					});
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
					// Screen share system audio — play it directly. The element stays
					// until the track ends: like the video track, it is reused for
					// every share this user starts.
					const screenAudio = document.createElement('audio');
					screenAudio.setAttribute('data-screen-audio', 'true');
					screenAudio.autoplay = true;
					screenAudio.srcObject = new MediaStream([event.track]);
					document.body.appendChild(screenAudio);
					screenAudio.play().catch(() => {});
					event.track.addEventListener('ended', () => {
						screenAudio.remove();
					});
				}
				return;
			}

			// Regular voice audio track
			// Deduplicate: if we already have an audio element for this stream, skip
			const existing = document.querySelector(`audio[data-voice-stream="${streamId}"]`);
			if (existing) return;

			const audio = document.createElement('audio');
			audio.setAttribute('data-voice-remote', 'true');
			audio.setAttribute('data-voice-stream', streamId);
			audio.autoplay = true;
			audio.srcObject = stream;
			if (deafened) audio.muted = true;
			document.body.appendChild(audio);
			audio.play().catch(() => {});
		};

		// Set remote description first so transceivers are created from the offer
		await pc.setRemoteDescription(new RTCSessionDescription(data.sdp as RTCSessionDescriptionInit));

		// Parse pre-allocated transceiver MIDs from initial offer
		const mids = data.transceiver_mids as Record<string, string> | undefined;
		if (mids) {
			micMid = mids.mic_audio ?? null;
			cameraMid = mids.camera_video ?? null;
			screenVideoMid = mids.screen_video ?? null;
			screenAudioMid = mids.screen_audio ?? null;
		}

		// The server pre-allocates these as recvonly (it receives our mic /
		// camera / screen). A transceiver the browser created from a recvonly
		// remote offer defaults to a non-sending direction, and replaceTrack()
		// does NOT change direction — so without this the answer negotiates
		// these m-lines as non-sending and the browser transmits nothing (the
		// server never sees the track and OnTrack never fires). Pre-negotiate
		// all four as sendonly here, before createAnswer, so the mic flows
		// immediately and camera/screen can later attach via replaceTrack with
		// zero renegotiation.
		for (const mid of [micMid, cameraMid, screenVideoMid, screenAudioMid]) {
			if (!mid) continue;
			const tr = pc.getTransceivers().find((t) => t.mid === mid);
			if (tr) tr.direction = 'sendonly';
		}

		// Get local audio
		localStream = await navigator.mediaDevices.getUserMedia({
			audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true }
		});
		const audioTrack = localStream.getAudioTracks()[0];
		if (audioTrack) {
			audioTrack.enabled = !muted;
			// Attach mic to pre-allocated transceiver by MID
			const micTr = micMid ? pc.getTransceivers().find(t => t.mid === micMid) : null;
			if (micTr) {
				await micTr.sender.replaceTrack(audioTrack);
			} else {
				pc.addTrack(audioTrack, localStream);
			}
		}

		const answer = await pc.createAnswer();
		await pc.setLocalDescription(answer);

		wsSend(ws, {
			type: 'voice_answer',
			channel_id: currentChannelId,
			sdp: answer
		});

		// Start speaking detection on local mic
		startSpeakingDetection(ws, localStream);
		console.log('[voice] initial connection established, answer sent');
	} catch (e) {
		const msg = e instanceof Error ? e.message : String(e);
		console.error('Voice offer handling failed:', e);
		setError('Voice connection failed: ' + msg);
	}
}

function handleIceCandidate(data: Record<string, unknown>) {
	if (!isForThisTabsCall(data)) return;
	if (pc && data.candidate) {
		pc.addIceCandidate(new RTCIceCandidate(data.candidate as RTCIceCandidateInit)).catch(e => {
			console.error('Failed to add ICE candidate:', e);
		});
	}
}

function handleState(data: Record<string, unknown>) {
	const channelId = data.channel_id as string;
	const list = data.participants as VoiceParticipant[] | undefined;
	if (channelId && list) {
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
	updateRemoteScreenStream();
	notifyScreenShare();
	notify();
}

function handleScreenShareStopped(_data: Record<string, unknown>) {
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
	if (list) {
		const p = list.find(u => u.user_id === userId);
		if (p) {
			p.speaking = speaking;
			notify();
		}
	}
}
