// Screen sound has its own sender, playback level and mute state. None of
// these controls should change the microphone or other people's voices.
export type ShareAudio = 'off' | 'tab' | 'system';

export function displayOptions(video: MediaTrackConstraints, audio: ShareAudio): DisplayMediaStreamOptions {
	const options = {
		video: audio === 'tab' ? { ...video, displaySurface: 'browser' } : video,
		audio: audio === 'off' ? false : {
			echoCancellation: false, noiseSuppression: false, autoGainControl: false
		},
		selfBrowserSurface: 'exclude',
		systemAudio: audio === 'system' ? 'include' : 'exclude',
		windowAudio: audio === 'system' ? 'system' : 'exclude'
	} as const;
	return options;
}

// Picker options are hints. Never silently substitute microphone or whole
// computer audio when the user asked for only a browser tab.
export function selectShareAudio(stream: MediaStream, preference: ShareAudio) {
	const video = stream.getVideoTracks()[0];
	const surface = video?.getSettings().displaySurface;
	const allowed = preference === 'system' || (preference === 'tab' && surface === 'browser');
	const audio = allowed ? stream.getAudioTracks().find(t => t.readyState === 'live') : undefined;
	for (const track of stream.getAudioTracks()) {
		if (track !== audio) {
			track.stop();
			stream.removeTrack(track);
		}
	}
	return audio;
}

export class StreamPlayback {
	private players = new Map<string, HTMLAudioElement>();
	private owner: string | null = null;
	private level = 100;
	private silent = false;
	private blocked = false;
	private graph?: { context: AudioContext; gain: GainNode; element: HTMLAudioElement };

	constructor(private changed: () => void) {}

	get state() {
		return { available: !!this.owner, muted: this.silent, volume: this.level, blocked: this.blocked };
	}

	private get player() {
		return this.owner ? this.players.get(this.owner) : undefined;
	}

	attach(userId: string, track: MediaStreamTrack) {
		const previous = this.players.get(userId);
		if (previous) this.remove(userId, previous);
		const el = document.createElement('audio');
		el.dataset.screenAudio = 'true';
		el.srcObject = new MediaStream([track]);
		document.body.appendChild(el);
		this.players.set(userId, el);
		track.addEventListener('ended', () => this.remove(userId, el), { once: true });
		if (userId === this.owner) this.play();
	}

	// A pre-negotiated receiver exists for each peer, including peers that
	// never share audio. Only play the current sharer with a live audio grant.
	select(userId: string | null) {
		if (this.owner === userId) return;
		this.player?.pause();
		this.releaseGraph();
		this.blocked = false;
		this.owner = userId;
		if (userId) this.play();
	}

	private releaseGraph() {
		if (!this.graph) return;
		this.graph.gain.disconnect();
		void this.graph.context.close().catch(() => {});
		this.graph = undefined;
	}

	private remove(userId: string, el: HTMLAudioElement) {
		if (this.players.get(userId) !== el) return;
		if (this.graph?.element === el) this.releaseGraph();
		el.pause();
		el.srcObject = null;
		el.remove();
		this.players.delete(userId);
	}

	private setBlocked(value: boolean) {
		if (this.blocked === value) return;
		this.blocked = value;
		this.changed();
	}

	private applyLevel(el: HTMLAudioElement) {
		if (!this.graph) {
			// Some mobile browsers ignore changes to element volume. Only
			// start Web Audio when a volume gesture actually needs it.
			try { el.volume = this.level / 100; } catch { /* read back below */ }
			if (Math.abs(el.volume - this.level / 100) > 0.001) {
				const context = new AudioContext();
				const source = context.createMediaStreamSource(el.srcObject as MediaStream);
				const gain = context.createGain();
				el.muted = true;
				gain.gain.value = 0;
				source.connect(gain).connect(context.destination);
				this.graph = { context, gain, element: el };
			}
		}
		if (this.graph) this.graph.gain.gain.value = this.silent ? 0 : this.level / 100;
		else el.muted = this.silent;
	}

	play() {
		const el = this.player;
		if (!el) return;
		try {
			this.applyLevel(el);
			const result = this.graph ? this.graph.context.resume() : el.play();
			result.then(() => {
				if (this.player === el) this.setBlocked(false);
			}).catch(() => {
				if (this.player === el) this.setBlocked(true);
			});
		} catch {
			this.setBlocked(true);
		}
	}

	toggleMute() {
		this.silent = !this.silent;
		this.play();
		this.changed();
	}

	setVolume(value: number) {
		if (!Number.isFinite(value)) return;
		this.silent = value <= 0;
		if (!this.silent) this.level = Math.min(100, value);
		this.play();
		this.changed();
	}

	reset() {
		this.select(null);
		for (const [id, el] of this.players) this.remove(id, el);
		this.level = 100;
		this.silent = false;
		this.blocked = false;
	}
}
