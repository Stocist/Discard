export type StreamMode = 'text' | 'motion';
export type ShareResolution = 'auto' | '720p' | '1080p' | '4k';

const presets = {
	'720p': { longEdge: 1280, text: 2_000_000, motion: 3_000_000 },
	'1080p': { longEdge: 1920, text: 3_000_000, motion: 6_000_000 },
	'4k': { longEdge: 3840, text: 8_000_000, motion: 16_000_000 }
};
const fps = { text: 15, motion: 30 };

export function screenConstraints(resolution: ShareResolution, mode: StreamMode): MediaTrackConstraints {
	const constraints: MediaTrackConstraints = { frameRate: { ideal: fps[mode], max: fps[mode] } };
	if (resolution !== 'auto') {
		// The picker can return a portrait window. Limit the longest side and
		// let display capture retain the original aspect ratio and smaller sizes.
		const max = presets[resolution].longEdge;
		constraints.width = { max };
		constraints.height = { max };
	}
	return constraints;
}

function autoPreset(track: MediaStreamTrack) {
	try {
		const { width, height } = track.getSettings();
		if (width && height && width * height <= 1280 * 720) return presets['720p'];
	} catch {
		// Some capture sources don't report their dimensions.
	}
	return presets['1080p'];
}

function hintScreenContent(track: MediaStreamTrack, mode: StreamMode) {
	if (!('contentHint' in track)) return;
	// Older browsers may ignore 'text' but support the less specific 'detail'.
	for (const hint of mode === 'text' ? ['text', 'detail'] : ['motion']) {
		try {
			track.contentHint = hint;
			if (track.contentHint === hint) return;
		} catch {
			// A rejected hint must not prevent the sender limits from applying.
		}
	}
}

// Call after replaceTrack on the preallocated screen-video sender. Quality
// controls are optional: a browser rejecting them must still be able to share.
export async function applyScreenQuality(
	sender: RTCRtpSender,
	track: MediaStreamTrack,
	resolution: ShareResolution,
	mode: StreamMode
): Promise<void> {
	if (track.kind !== 'video' || track.readyState === 'ended' || sender.track !== track) return;
	hintScreenContent(track, mode);
	if (!sender.getParameters || !sender.setParameters) return;

	const preset = resolution === 'auto' ? autoPreset(track) : presets[resolution];
	const maxBitrate = preset[mode];
	const maxFramerate = fps[mode];
	const preference: RTCDegradationPreference = mode === 'text' ? 'maintain-resolution' : 'maintain-framerate';

	// Try all controls together first, then keep the supported caps. Capture
	// already limits frame rate even if the sender only accepts a bitrate.
	for (const attempt of [
		{ limits: { maxBitrate, maxFramerate }, preference },
		{ limits: { maxBitrate, maxFramerate } },
		{ limits: { maxBitrate }, preference },
		{ limits: { maxBitrate } },
		{ limits: { maxFramerate }, preference },
		{ limits: { maxFramerate } }
	]) {
		if (sender.track !== track) return;
		try {
			// Each attempt needs its own current transaction. Never add, remove
			// or reorder negotiated encodings, including on an empty sender.
			const parameters = sender.getParameters();
			if (!parameters.encodings?.length) return;
			for (const encoding of parameters.encodings) Object.assign(encoding, attempt.limits);
			if (attempt.preference) parameters.degradationPreference = attempt.preference;
			await sender.setParameters(parameters);
			return;
		} catch {
			// Browsers differ in which optional properties they accept.
		}
	}
}
