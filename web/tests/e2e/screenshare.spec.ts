import { expect, test, type Browser, type BrowserContext, type Page } from '@playwright/test';

// A browser context signed in as one of the dev users, with the microphone
// allowed and getDisplayMedia replaced by an animated canvas so a "screen" can
// be shared without a real display.
async function voiceContext(browser: Browser): Promise<BrowserContext> {
	const context = await browser.newContext({ ignoreHTTPSErrors: true, permissions: ['microphone'] });
	await context.addInitScript(() => {
		navigator.mediaDevices.getDisplayMedia = async () => {
			const canvas = document.createElement('canvas');
			canvas.width = 320;
			canvas.height = 180;
			const paint = canvas.getContext('2d')!;
			let frame = 0;
			setInterval(() => {
				paint.fillStyle = `hsl(${(frame++ * 11) % 360} 80% 50%)`;
				paint.fillRect(0, 0, canvas.width, canvas.height);
			}, 40);
			return canvas.captureStream(25);
		};
	});
	return context;
}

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

// Frames decoded so far by the screen share viewer, or -1 when no viewer is shown.
function viewerFrames(page: Page): Promise<number> {
	return page.evaluate(() => {
		const video = document.querySelector<HTMLVideoElement>('.screen-share-viewer video');
		if (!video) return -1;
		return video.videoWidth > 0 ? video.getVideoPlaybackQuality().totalVideoFrames : 0;
	});
}

async function expectToSeeScreen(page: Page, who: string) {
	await expect(page.locator('.screen-share-viewer'), `${who} should see the viewer`).toBeVisible({ timeout: 15_000 });
	await expect.poll(() => viewerFrames(page), { timeout: 20_000, message: `${who} should receive video` }).toBeGreaterThan(0);
	const before = await viewerFrames(page);
	await expect.poll(() => viewerFrames(page), { timeout: 20_000, message: `${who} should keep receiving video` }).toBeGreaterThan(before);
}

test('screen sharing works a second time, for late joiners, and from a different sharer', async ({ browser }) => {
	test.setTimeout(120_000);
	const firstContext = await voiceContext(browser);
	const setup = await firstContext.newPage();
	await setup.goto('/api/me?dev_user=0');
	const serverResponse = await setup.request.post('/api/servers', { data: { name: `Screen E2E ${Date.now()}` } });
	expect(serverResponse.ok()).toBeTruthy();
	const server = await serverResponse.json();
	const channelResponse = await setup.request.post(`/api/servers/${server.id}/channels`, {
		data: { name: 'Screen Test', type: 'voice' }
	});
	expect(channelResponse.ok()).toBeTruthy();
	await setup.close();

	const first = await openServer(firstContext, 0, server.id);
	await joinVoice(first);
	const secondContext = await voiceContext(browser);
	const second = await openServer(secondContext, 1, server.id);
	await joinVoice(second);

	// First share.
	await first.locator('button.voice-btn[title="Share Screen"]').click();
	await expectToSeeScreen(second, 'second user (first share)');

	// Stop, then share again in the same session.
	await first.locator('button.voice-btn[title="Stop Sharing"]').click();
	await expect(second.locator('.screen-share-viewer')).toHaveCount(0);
	await first.locator('button.voice-btn[title="Share Screen"]').click();
	await expectToSeeScreen(second, 'second user (second share)');
	// The element that plays the sharer's system audio must outlive the first
	// share too: the browser does not hand that track over a second time.
	await expect(second.locator('audio[data-screen-audio]')).not.toHaveCount(0);

	// Someone who joins while the share is running sees it too.
	const thirdContext = await voiceContext(browser);
	const third = await openServer(thirdContext, 2, server.id);
	await joinVoice(third, 'Someone is sharing');
	await expectToSeeScreen(third, 'third user (joined during the share)');

	// A different person shares next; everyone else sees that person's screen.
	await first.locator('button.voice-btn[title="Stop Sharing"]').click();
	await expect(third.locator('.screen-share-viewer')).toHaveCount(0);
	await second.locator('button.voice-btn[title="Share Screen"]').click();
	await expectToSeeScreen(third, 'third user (second sharer)');
	await expectToSeeScreen(first, 'first user (second sharer)');

	await firstContext.close();
	await secondContext.close();
	await thirdContext.close();
});
