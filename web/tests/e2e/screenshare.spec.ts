import { expect, test, type BrowserContext, type Page } from '@playwright/test';
import { mediaContext, startShare } from './media';

async function openServer(context: BrowserContext, devUser: number, serverId: string): Promise<Page> {
	const page = await context.newPage();
	await page.goto(`/api/me?dev_user=${devUser}`);
	await page.goto(`/servers/${serverId}`);
	return page;
}

// Joins the voice channel and waits for the share button to say what it should:
// "Share Screen" normally, "Someone is sharing" for a person who joins while a
// share is running.
async function joinVoice(page: Page, shareButton = 'Share Screen') {
	const voiceButton = page.locator('button.voice-channel', { hasText: 'Screen Test' });
	await expect(voiceButton).toBeVisible();
	await voiceButton.click();
	await expect(page.locator('.voice-panel')).toBeVisible();
	await expect(page.locator(`button.voice-btn[title="${shareButton}"]`)).toBeVisible({ timeout: 15_000 });
}

// Firefox can report zero totalVideoFrames for a playing MediaStream.
// Sample the changing canvas colour on the receiving page to catch a frozen
// frame from a previous share as well as a blank viewer.
async function expectVideo(page: Page, selector: string, who: string) {
	const video = page.locator(selector);
	await expect(video, who).toBeVisible({ timeout: 15_000 });
	const colour = () => video.evaluate((node: HTMLVideoElement) => {
		if (!node.videoWidth || node.readyState < HTMLMediaElement.HAVE_CURRENT_DATA) return null;
		const canvas = document.createElement('canvas');
		canvas.width = canvas.height = 1;
		const paint = canvas.getContext('2d')!;
		paint.drawImage(node, 0, 0, 1, 1);
		const [r, g, b] = paint.getImageData(0, 0, 1, 1).data;
		return Math.max(r, g, b) - Math.min(r, g, b) > 80 ? [r, g, b] : null;
	});
	let before: number[] | null = null;
	await expect.poll(async () => {
		const next = await colour();
		if (!next) return false;
		if (!before) before = next;
		const initial = before;
		return next.some((value, i) => Math.abs(value - initial[i]) > 30);
	}, { timeout: 20_000, message: who }).toBe(true);
}

function expectToSeeScreen(page: Page, who: string) {
	return expectVideo(page, '.screen-share-viewer video', who);
}

async function createScreenTestServer(context: BrowserContext): Promise<string> {
	const setup = await context.newPage();
	await setup.goto('/api/me?dev_user=0');
	const serverResponse = await setup.request.post('/api/servers', { data: { name: `Screen E2E ${Date.now()}` } });
	expect(serverResponse.ok()).toBeTruthy();
	const server = await serverResponse.json();
	const channelResponse = await setup.request.post(`/api/servers/${server.id}/channels`, {
		data: { name: 'Screen Test', type: 'voice' }
	});
	expect(channelResponse.ok()).toBeTruthy();
	await setup.close();
	return server.id;
}

test('camera, repeated screen shares, late joiners and switching sharers', async ({ browser }) => {
	test.setTimeout(120_000);
	const firstContext = await mediaContext(browser);
	const serverId = await createScreenTestServer(firstContext);

	const first = await openServer(firstContext, 0, serverId);
	await joinVoice(first);
	const secondContext = await mediaContext(browser);
	const second = await openServer(secondContext, 1, serverId);
	await joinVoice(second);
	// Wait for both calls to negotiate their media tracks. The controls
	// render immediately, even before a browser has answered the offer.
	for (const page of [first, second]) {
		await expect(page.locator('audio[data-voice-remote]')).not.toHaveCount(0, { timeout: 15_000 });
	}

	// Both pre-allocated video senders must work after the second user
	// joins. Verify the camera on the receiving page, away from the preview.
	await first.locator('button[title="Turn On Camera"]').click();
	await expectVideo(second, '.video-grid video', 'second user should see the first camera');
	await first.locator('button[title="Turn Off Camera"]').click();
	await expect(second.locator('.video-grid video')).toHaveCount(0);

	// First share.
	await startShare(first);
	await expectToSeeScreen(second, 'second user (first share)');

	// Stop, then share again in the same session.
	await first.locator('button.voice-btn[title="Stop Sharing"]').click();
	await expect(second.locator('.screen-share-viewer')).toHaveCount(0);
	await startShare(first);
	await expectToSeeScreen(second, 'second user (second share)');
	// The element that plays the sharer's system audio must outlive the first
	// share too: the browser does not hand that track over a second time.
	await expect(second.locator('audio[data-screen-audio]')).not.toHaveCount(0);

	// Someone who joins while the share is running sees it too.
	const thirdContext = await mediaContext(browser);
	const third = await openServer(thirdContext, 2, serverId);
	await joinVoice(third, 'Someone is sharing');
	await expectToSeeScreen(third, 'third user (joined during the share)');

	// A different person shares next; everyone else sees that person's screen.
	await first.locator('button.voice-btn[title="Stop Sharing"]').click();
	await expect(third.locator('.screen-share-viewer')).toHaveCount(0);
	await startShare(second);
	await expectToSeeScreen(third, 'third user (second sharer)');
	await expectToSeeScreen(first, 'first user (second sharer)');

	for (const page of [first, second, third]) await page.getByTitle('Disconnect').click();
	await firstContext.close();
	await secondContext.close();
	await thirdContext.close();
});

test('a receiver keeps seeing the camera after the sender rejoins and switches to screen sharing', async ({ browser }) => {
	test.setTimeout(120_000);
	const receiverContext = await mediaContext(browser);
	const senderContext = await mediaContext(browser);
	try {
		const serverId = await createScreenTestServer(receiverContext);
		const receiver = await openServer(receiverContext, 0, serverId);
		const sender = await openServer(senderContext, 1, serverId);
		await joinVoice(receiver);
		await expect(receiver.locator('.voice-label')).toHaveText('Voice Connected', { timeout: 20_000 });

		async function checkCamera(stage: string) {
			await sender.getByTitle('Turn On Camera').click();
			const tile = receiver.locator('.video-grid video');
			await expect(tile).toBeVisible({ timeout: 15_000 });
			// After a leave, a retired receiver track can remain live but muted.
			// Check the number of bound tracks and actual changing pixels.
			// Chromium can report muted even as the track decodes frames.
			await expect.poll(() => tile.evaluate((video: HTMLVideoElement) => {
				const stream = video.srcObject;
				if (!(stream instanceof MediaStream)) return [];
				return stream.getVideoTracks().map(track => track.readyState);
			}), { timeout: 10_000, message: stage }).toEqual(['live']);
			await expectVideo(receiver, '.video-grid video', stage);
			await sender.getByTitle('Turn Off Camera').click();
			await expect(tile).toHaveCount(0);
		}

		// Only the sender leaves. Reloading the receiver would hide stale tracks.
		for (let join = 1; join <= 3; join++) {
			await joinVoice(sender);
			await expect(sender.locator('.voice-label')).toHaveText('Voice Connected', { timeout: 20_000 });
			await expect(receiver.locator('.voice-participant')).toHaveCount(2);
			await checkCamera(`join ${join}, before sharing`);
			await startShare(sender);
			await expectToSeeScreen(receiver, `join ${join}, screen`);
			await sender.getByTitle('Stop Sharing').click();
			await expect(receiver.locator('.screen-share-viewer')).toHaveCount(0);
			await checkCamera(`join ${join}, after sharing`);
			await sender.getByTitle('Disconnect').click();
			await expect(sender.locator('.voice-panel')).toHaveCount(0);
			await expect(receiver.locator('.voice-participant')).toHaveCount(1);
		}
		await receiver.getByTitle('Disconnect').click();
	} finally {
		await Promise.all([senderContext.close(), receiverContext.close()]);
	}
});
