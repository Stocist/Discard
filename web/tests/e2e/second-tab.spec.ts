import { expect, test, type Browser, type BrowserContext, type Page } from '@playwright/test';

type CallActivity = { micRequests: number; connections: number };
type CallWindow = { __callActivity: CallActivity };

// A browser context that counts what its pages do about a call: how often the
// microphone is asked for and how many call connections are opened.
async function countingContext(browser: Browser): Promise<BrowserContext> {
	const context = await browser.newContext({ ignoreHTTPSErrors: true, permissions: ['microphone'] });
	await context.addInitScript(() => {
		const activity: CallActivity = { micRequests: 0, connections: 0 };
		(window as unknown as CallWindow).__callActivity = activity;
		const getUserMedia = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
		navigator.mediaDevices.getUserMedia = (constraints) => {
			activity.micRequests++;
			return getUserMedia(constraints);
		};
		const NativeConnection = window.RTCPeerConnection;
		window.RTCPeerConnection = class extends NativeConnection {
			constructor(configuration?: RTCConfiguration) {
				super(configuration);
				activity.connections++;
			}
		};
	});
	return context;
}

function callActivity(page: Page): Promise<CallActivity> {
	return page.evaluate(() => ({ ...(window as unknown as CallWindow).__callActivity }));
}

async function openServer(context: BrowserContext, devUser: number, serverId: string): Promise<Page> {
	const page = await context.newPage();
	await page.goto(`/api/me?dev_user=${devUser}`);
	await page.goto(`/servers/${serverId}`);
	await expect(page.locator('button.voice-channel', { hasText: 'Tab Test' })).toBeVisible();
	return page;
}

async function joinVoice(page: Page) {
	await page.locator('button.voice-channel', { hasText: 'Tab Test' }).click();
	await expect(page.locator('.voice-panel')).toBeVisible();
}

test('a second tab of someone in a call does not open the microphone or answer the call', async ({ browser }) => {
	const callContext = await countingContext(browser);
	const setup = await callContext.newPage();
	await setup.goto('/api/me?dev_user=0');
	const serverResponse = await setup.request.post('/api/servers', { data: { name: `Tab E2E ${Date.now()}` } });
	expect(serverResponse.ok()).toBeTruthy();
	const server = await serverResponse.json();
	const channelResponse = await setup.request.post(`/api/servers/${server.id}/channels`, {
		data: { name: 'Tab Test', type: 'voice' }
	});
	expect(channelResponse.ok()).toBeTruthy();
	await setup.close();

	const callPage = await openServer(callContext, 0, server.id);
	await joinVoice(callPage);
	await expect.poll(() => callActivity(callPage).then((activity) => activity.connections), { timeout: 20_000 }).toBe(1);

	// The same person has the app open somewhere else and is not in the call there.
	const idleContext = await countingContext(browser);
	const idlePage = await openServer(idleContext, 0, server.id);

	// Someone else joins. The server then sends the first person a new offer,
	// and it reaches every connection that person has, the idle one included.
	const otherContext = await countingContext(browser);
	const otherPage = await openServer(otherContext, 1, server.id);
	await joinVoice(otherPage);
	await expect(callPage.locator('audio[data-voice-remote]')).not.toHaveCount(0, { timeout: 20_000 });

	// The offer was for the tab in the call. The idle one must leave it alone.
	await idlePage.waitForTimeout(1000);
	expect(await callActivity(idlePage)).toEqual({ micRequests: 0, connections: 0 });
	expect((await callActivity(callPage)).connections).toBe(1);

	await callContext.close();
	await idleContext.close();
	await otherContext.close();
});
