import { expect, test as base, type Page } from '@playwright/test';
import { mediaContext, openShareDialog, startShare, type DisplayCapture } from './media';

type Call = { sharer: Page; viewer: Page };
type StreamWindow = typeof window & { displayCapture: DisplayCapture; peer: RTCPeerConnection };

const test = base.extend<{ call: Call }>({
	call: async ({ browser }, use) => {
		const sender = await mediaContext(browser);
		const receiver = await mediaContext(browser, { testPlayback: true });
		try {
			await receiver.addInitScript(() => {
				window.RTCPeerConnection = class extends RTCPeerConnection {
					constructor(config?: RTCConfiguration) {
						super(config);
						(window as StreamWindow).peer = this;
					}
				};
			});
			await sender.request.get('/api/me?dev_user=0');
			const created = await sender.request.post('/api/servers', { data: { name: `Stream ${Date.now()}` } });
			expect(created.ok()).toBeTruthy();
			const { id } = await created.json();
			const channel = await sender.request.post(`/api/servers/${id}/channels`, {
				data: { name: 'Stream Test', type: 'voice' }
			});
			expect(channel.ok()).toBeTruthy();
			const sharer = await sender.newPage();
			const viewer = await receiver.newPage();
			await viewer.request.get('/api/me?dev_user=1');
			for (const page of [sharer, viewer]) {
				await page.goto(`/servers/${id}`);
				await page.locator('button.voice-channel', { hasText: 'Stream Test' }).click();
				await expect(page.locator('.voice-label')).toHaveText('Voice Connected', { timeout: 20_000 });
			}
			await expect(viewer.locator('audio[data-screen-audio]')).toHaveCount(1);
			await use({ sharer, viewer });
			for (const page of [sharer, viewer]) await page.getByTitle('Disconnect').click();
		} finally {
			await Promise.all([sender.close(), receiver.close()]);
		}
	}
});

async function mockCapture(sharer: Page, surface: DisplayCapture['surface'], withAudio = true) {
	await sharer.evaluate(capture => {
		(window as StreamWindow).displayCapture = capture;
	}, { surface, withAudio, requests: [] });
}

async function shareWithDefaultAudio(sharer: Page, surface: DisplayCapture['surface']) {
	await mockCapture(sharer, surface);
	await startShare(sharer, async dialog => {
		await expect(dialog.getByLabel('Share audio', { exact: true })).toHaveValue('tab');
	});
}

async function videoOnly({ sharer, viewer }: Call) {
	await expect(sharer.getByText('Video only', { exact: true })).toBeVisible();
	await expect(viewer.locator('.screen-share-viewer').getByText('Video only', { exact: true })).toBeVisible();
	await expect(viewer.getByLabel('Stream volume')).toHaveCount(0);
	await expect(viewer.locator('audio[data-screen-audio]')).toHaveJSProperty('paused', true);
	await changingVideo(viewer);
}

// Sample a colour from the animated camera substitute on the receiving page.
// An old frozen frame should not pass just because the viewer is still visible.
async function changingVideo(viewer: Page) {
	const video = viewer.locator('.screen-share-viewer video');
	await expect(video).toBeVisible();
	let first: string | undefined;
	await expect.poll(async () => {
		const colour = await video.evaluate((el: HTMLVideoElement) => {
			if (!el.videoWidth || el.readyState < 2) return '';
			const ctx = document.createElement('canvas').getContext('2d')!;
			ctx.drawImage(el, 0, 0, 1, 1);
			const [r, g, b] = ctx.getImageData(0, 0, 1, 1).data;
			return Math.max(r, g, b) - Math.min(r, g, b) > 80 ? [r, g, b].join() : '';
		});
		if (!colour) return false;
		first ??= colour;
		return colour !== first;
	}, { timeout: 15_000, message: 'Shared video must continue decoding' }).toBe(true);
}

// Both senders use Opus. Track-scoped reports prevent ordinary microphone
// traffic from being mistaken for sound from the shared surface.
async function audioStats(viewer: Page) {
	return viewer.evaluate(async () => {
		const { peer } = window as StreamWindow;
		const packets = async (selector: string) => {
			const el = document.querySelector<HTMLAudioElement>(selector)!;
			const track = (el.srcObject as MediaStream).getAudioTracks()[0];
			const stats = await peer.getStats(track);
			let count = 0;
			stats.forEach(s => {
				if (s.type === 'inbound-rtp' && s.kind === 'audio') count += s.packetsReceived;
			});
			return count;
		};
		return {
			voice: await packets('audio[data-voice-remote]'),
			stream: await packets('audio[data-screen-audio]'),
			micEnabled: peer.getSenders().find(s => s.track?.kind === 'audio')?.track?.enabled
		};
	});
}

test('share settings only appear on request and only Choose screen starts capture', async ({ call }) => {
	const { sharer, viewer } = call;
	await mockCapture(sharer, 'browser');
	const requests = () => sharer.evaluate(() => (window as StreamWindow).displayCapture.requests);
	const controls = ['Stream mode', 'Share resolution', 'Share audio'];
	async function expectHiddenSettings() {
		await expect(sharer.getByRole('dialog', { name: 'Share your screen' })).toBeHidden();
		for (const label of controls) await expect(sharer.getByLabel(label, { exact: true })).toBeHidden();
	}
	await expectHiddenSettings();
	for (const dismiss of ['Cancel', 'Escape']) {
		const dialog = await openShareDialog(sharer);
		for (const label of controls) await expect(dialog.getByLabel(label, { exact: true })).toBeVisible();
		expect(await requests()).toEqual([]);
		if (dismiss === 'Cancel') await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
		else await sharer.keyboard.press('Escape');
		await expectHiddenSettings();
		await expect(sharer.getByTitle('Share Screen', { exact: true })).toBeEnabled();
		expect(await requests()).toEqual([]);
	}

	await startShare(sharer, async dialog => {
		await dialog.getByLabel('Stream mode').selectOption('text');
		await dialog.getByLabel('Share resolution').selectOption('720p');
		await dialog.getByLabel('Share audio').selectOption('off');
		expect(await requests()).toEqual([]);
	});
	await expectHiddenSettings();
	expect(await requests()).toMatchObject([{
		audio: false,
		video: { frameRate: { max: 15 }, width: { max: 1280 }, height: { max: 1280 } }
	}]);
	await videoOnly(call);
	await sharer.getByTitle('Stop Sharing').click();
	await expect(viewer.locator('.screen-share-viewer')).toHaveCount(0);
	await expect(sharer.getByTitle('Share Screen', { exact: true })).toBeEnabled();
	await expectHiddenSettings();
	expect(await requests()).toHaveLength(1);
});

test('shared audio and video continue through deafen, independently of voice and microphone mute', async ({ call, browserName }) => {
	const { sharer, viewer } = call;
	const player = viewer.locator('audio[data-screen-audio]');
	const control = (title: string) => viewer.getByTitle(title, { exact: true });
	await expect.poll(async () => (await audioStats(viewer)).voice).toBeGreaterThan(0);
	expect((await audioStats(viewer)).stream).toBe(0);
	await shareWithDefaultAudio(sharer, 'browser');
	await expect(sharer.getByText('Sharing audio', { exact: true })).toBeVisible();
	await expect(control('Mute stream')).toBeVisible();
	await expect.poll(async () => (await audioStats(viewer)).stream).toBeGreaterThan(10);
	await expect(player).toHaveJSProperty('paused', false);

	// WebKit has no process mute switch. Its test media elements are forced
	// silent, so only exercise physical element levels in muted processes.
	if (browserName !== 'webkit') {
		const level = viewer.getByLabel('Stream volume');
		const volume = () => player.evaluate((el: HTMLAudioElement) => el.volume);
		await level.fill('37');
		await expect.poll(volume).toBeCloseTo(0.37, 3);
		await control('Mute stream').click();
		await expect(player).toHaveJSProperty('muted', true);
		await expect(viewer.locator('audio[data-voice-remote]')).toHaveJSProperty('muted', false);
		expect((await audioStats(viewer)).micEnabled).toBe(true);
		await control('Unmute stream').click();
		await expect.poll(volume).toBeCloseTo(0.37, 3);
	}

	await control('Deafen').click();
	await expect(control('Unmute')).toBeVisible();
	await expect(sharer.getByLabel('Deafened')).toBeVisible();
	await expect(sharer.getByLabel('Muted', { exact: true })).toBeVisible();
	await expect(viewer.locator('audio[data-voice-remote]')).toHaveJSProperty('muted', true);
	expect((await audioStats(viewer)).micEnabled).toBe(false);
	if (browserName !== 'webkit') await expect(player).toHaveJSProperty('muted', false);
	await expect(player).toHaveJSProperty('paused', false);
	const atDeafen = await audioStats(viewer);
	// Let the receiver drain voice packets already in flight.
	await expect.poll(async () => (await audioStats(viewer)).stream).toBeGreaterThan(atDeafen.stream + 12);
	const before = await audioStats(viewer);
	await changingVideo(viewer);
	await expect.poll(async () => (await audioStats(viewer)).stream).toBeGreaterThan(before.stream + 12);
	expect((await audioStats(viewer)).voice).toBe(before.voice);

	await control('Undeafen').click();
	await expect.poll(async () => (await audioStats(viewer)).voice).toBeGreaterThan(before.voice);
	expect((await audioStats(viewer)).micEnabled).toBe(true);
	await control('Mute').click();
	await control('Deafen').click();
	await control('Undeafen').click();
	expect((await audioStats(viewer)).micEnabled).toBe(false);
	await control('Deafen').click();
	await control('Unmute').click();
	await expect(control('Deafen')).toBeVisible();
	await expect(sharer.getByLabel('Deafened')).toHaveCount(0);
	expect((await audioStats(viewer)).micEnabled).toBe(true);
});

test('tab-only sharing discards monitor audio, and ended or missing audio leaves video working', async ({ call }) => {
	const { sharer, viewer } = call;
	const stop = async () => {
		await sharer.getByTitle('Stop Sharing').click();
		await expect(viewer.locator('.screen-share-viewer')).toHaveCount(0);
	};
	await shareWithDefaultAudio(sharer, 'monitor');
	await videoOnly(call);
	expect(await sharer.evaluate(() => (window as StreamWindow).displayCapture.track?.readyState)).toBe('ended');
	expect((await audioStats(viewer)).stream).toBe(0);
	await stop();

	await mockCapture(sharer, 'monitor');
	await startShare(sharer, async dialog => {
		await dialog.getByLabel('Share audio').selectOption('system');
		await dialog.getByLabel('Stream mode').selectOption('motion');
		await dialog.getByLabel('Share resolution').selectOption('720p');
	});
	await expect.poll(async () => (await audioStats(viewer)).stream).toBeGreaterThan(5);
	await expect(viewer.getByTitle('Mute stream')).toBeVisible();
	await sharer.getByTitle('Mute shared audio').click();
	await expect(sharer.getByText('Audio muted', { exact: true })).toBeVisible();
	await expect(viewer.locator('.screen-share-viewer').getByText('Video only')).toBeVisible();
	await expect(viewer.locator('audio[data-screen-audio]')).toHaveJSProperty('paused', true);
	const paused = await audioStats(viewer);
	await expect.poll(async () => (await audioStats(viewer)).voice).toBeGreaterThan(paused.voice);
	await sharer.getByTitle('Resume shared audio').click();
	await expect(viewer.getByTitle('Mute stream')).toBeVisible();
	await expect.poll(async () => (await audioStats(viewer)).stream).toBeGreaterThan(paused.stream + 10);
	await sharer.evaluate(() => {
		const track = (window as StreamWindow).displayCapture.track!;
		track.stop();
		// stop() alone does not send the browser's source-ended event.
		track.dispatchEvent(new Event('ended'));
	});
	await videoOnly(call);
	await stop();

	await mockCapture(sharer, 'browser', false);
	await startShare(sharer);
	await videoOnly(call);
	await stop();
	await mockCapture(sharer, 'browser');
	await startShare(sharer, async dialog => {
		await dialog.getByLabel('Share audio').selectOption('off');
	});
	await videoOnly(call);
	expect(await sharer.evaluate(() => (window as StreamWindow).displayCapture.requestedAudio)).toBe(false);
});
