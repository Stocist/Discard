import { expect, test } from '@playwright/test';
import { applyScreenQuality, screenConstraints } from '../../src/lib/streamQuality';

function screen(width = 1920, height = 1080): MediaStreamTrack {
	return {
		kind: 'video',
		readyState: 'live',
		contentHint: '',
		getSettings: () => ({ width, height })
	} as MediaStreamTrack;
}

// Keep the mock strict about transaction and encoding identity, even when
// a browser rejects a write. Assertions run outside the helper's catch.
function recorder(track: MediaStreamTrack, reject?: (params: RTCRtpSendParameters) => boolean) {
	const reads: RTCRtpSendParameters[] = [];
	const writes: RTCRtpSendParameters[] = [];
	const sender = {
		track,
		getParameters() {
			const params: RTCRtpSendParameters = {
				transactionId: String(reads.length + 1),
				encodings: [{ rid: 'a', active: true }, { rid: 'b', active: false, scaleResolutionDownBy: 2 }],
				headerExtensions: [], codecs: [], rtcp: {}
			};
			reads.push(params);
			return params;
		},
		async setParameters(params: RTCRtpSendParameters) {
			writes.push(params);
			if (reject?.(params)) throw new Error('Unsupported sender setting');
		}
	} as RTCRtpSender;
	return { sender, reads, writes };
}

test('display constraints bound either orientation without forcing a size or aspect ratio', () => {
	for (const [resolution, max] of [['720p', 1280], ['1080p', 1920], ['4k', 3840]] as const) {
		expect(screenConstraints(resolution, 'text')).toEqual({
			width: { max }, height: { max }, frameRate: { ideal: 15, max: 15 }
		});
	}
	expect(screenConstraints('auto', 'motion')).toEqual({ frameRate: { ideal: 30, max: 30 } });
});

test('screen presets set the requested limits without changing the negotiated encodings', async () => {
	for (const [resolution, text, motion] of [['720p', 2, 3], ['1080p', 3, 6], ['4k', 8, 16]] as const) {
		for (const mode of ['text', 'motion'] as const) {
			const track = screen();
			const { sender, reads, writes } = recorder(track);
			await applyScreenQuality(sender, track, resolution, mode);
			expect(track.contentHint).toBe(mode);
			expect(writes).toHaveLength(1);
			expect(writes[0]).toBe(reads[0]);
			const caps = {
				maxBitrate: (mode === 'text' ? text : motion) * 1_000_000,
				maxFramerate: mode === 'text' ? 15 : 30
			};
			expect(writes[0].encodings).toEqual([
				{ rid: 'a', active: true, ...caps },
				{ rid: 'b', active: false, scaleResolutionDownBy: 2, ...caps }
			]);
			expect(writes[0].degradationPreference).toBe(mode === 'text' ? 'maintain-resolution' : 'maintain-framerate');
		}
	}
});

test('Auto uses the captured pixel count and never spends the 4K bitrate automatically', async () => {
	for (const [width, height, mbps] of [[640, 480, 3], [720, 1280, 3], [1080, 1920, 6], [3840, 2160, 6], [0, 0, 6]]) {
		const track = screen(width, height);
		const { sender, writes } = recorder(track);
		await applyScreenQuality(sender, track, 'auto', 'motion');
		expect(writes[0].encodings[0].maxBitrate).toBe(mbps * 1_000_000);
	}
});

test('unsupported text hint and frame cap fall back independently, with fresh sender transactions', async () => {
	const track = screen();
	let hint = '';
	Object.defineProperty(track, 'contentHint', {
		get: () => hint,
		set: value => { if (value !== 'text') hint = value; }
	});
	const { sender, reads, writes } = recorder(track, p => p.encodings[0].maxFramerate !== undefined);
	await applyScreenQuality(sender, track, '1080p', 'text');
	expect(hint).toBe('detail');
	expect(writes.map(p => p.transactionId)).toEqual(['1', '2', '3']);
	for (const [i, write] of writes.entries()) expect(write).toBe(reads[i]);
	expect(writes.at(-1)?.encodings[0]).toEqual({ rid: 'a', active: true, maxBitrate: 3_000_000 });
	expect(writes.at(-1)?.degradationPreference).toBe('maintain-resolution');
});

test('losing preference support keeps both caps and an empty sender gets no synthetic encoding', async () => {
	const track = screen();
	const { sender, writes } = recorder(track, p => Boolean(p.degradationPreference));
	await applyScreenQuality(sender, track, '720p', 'motion');
	expect(writes).toHaveLength(2);
	expect(writes[1].degradationPreference).toBeUndefined();
	expect(writes[1].encodings[0]).toMatchObject({ maxFramerate: 30, maxBitrate: 3_000_000 });
	sender.getParameters = () => ({ ...writes[1], encodings: [] });
	await applyScreenQuality(sender, track, 'auto', 'text');
	expect(writes).toHaveLength(2);
});

test('optional settings can all fail without stopping a share or touching other tracks', async () => {
	const track = screen();
	Object.freeze(track);
	const { sender, writes } = recorder(track, () => true);
	await applyScreenQuality(sender, track, '4k', 'motion');
	expect(writes.length).toBeGreaterThan(0);
	const camera = screen();
	const mic = { ...screen(), kind: 'audio' } as MediaStreamTrack;
	const other = recorder(camera);
	const audio = recorder(mic);
	await applyScreenQuality(other.sender, track, 'auto', 'text');
	await applyScreenQuality(audio.sender, mic, 'auto', 'motion');
	expect(other.reads).toHaveLength(0);
	expect(audio.reads).toHaveLength(0);
	expect(mic.contentHint).toBe('');
	expect(camera.contentHint).toBe('');
});

test('a stopped share cannot retry a rejected setting on its replacement', async () => {
	const track = screen();
	const replacement = screen();
	const { sender, writes } = recorder(track, () => {
		Object.defineProperty(sender, 'track', { value: replacement });
		return true;
	});
	await applyScreenQuality(sender, track, '720p', 'text');
	expect(writes).toHaveLength(1);
	expect(replacement.contentHint).toBe('');
});
