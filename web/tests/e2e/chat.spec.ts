import { expect, test, type Page } from '@playwright/test';

type SocketWindow = { __discardSockets: WebSocket[] };

// Number of app WebSocket connections that are currently open in the page.
function openSockets(page: Page): Promise<number> {
	return page.evaluate(
		() => (window as unknown as SocketWindow).__discardSockets.filter((socket) => socket.readyState === WebSocket.OPEN).length
	);
}

test('chat recovers when the WebSocket drops and keeps an unsent message', async ({ browser }) => {
	const context = await browser.newContext({ ignoreHTTPSErrors: true });
	await context.addInitScript(() => {
		// Record the app's own sockets (not the dev server's hot-reload socket)
		// so the test can drop the connection the way a server restart would.
		const NativeWebSocket = window.WebSocket;
		const sockets: WebSocket[] = [];
		(window as unknown as SocketWindow).__discardSockets = sockets;
		window.WebSocket = class extends NativeWebSocket {
			constructor(url: string | URL, protocols?: string | string[]) {
				super(url, protocols);
				if (String(url).includes('/api/ws')) sockets.push(this);
			}
		};
	});
	const page = await context.newPage();
	await page.goto('/api/me?dev_user=0');
	const serverResponse = await page.request.post('/api/servers', { data: { name: `Chat E2E ${Date.now()}` } });
	expect(serverResponse.ok()).toBeTruthy();
	const server = await serverResponse.json();

	await page.goto(`/servers/${server.id}`);
	const input = page.locator('textarea.message-input');
	await expect(input).toBeVisible();
	await expect.poll(() => openSockets(page)).toBe(1);

	await input.fill('before the drop');
	await input.press('Enter');
	await expect(page.locator('.message-content', { hasText: 'before the drop' })).toBeVisible();

	await page.evaluate(() => (window as unknown as SocketWindow).__discardSockets.forEach((socket) => socket.close()));
	await expect.poll(() => openSockets(page)).toBe(0);

	// Nothing can be sent right now, so the text has to stay in the box.
	await input.fill('typed while disconnected');
	await input.press('Enter');
	await expect(input).toHaveValue('typed while disconnected');

	// The page reconnects on its own, and the kept text can then be sent.
	await expect.poll(() => openSockets(page), { timeout: 15_000 }).toBe(1);
	await input.press('Enter');
	await expect(page.locator('.message-content', { hasText: 'typed while disconnected' })).toBeVisible();
	await expect(input).toHaveValue('');
	// History from before the drop is still there after the reconnect.
	await expect(page.locator('.message-content', { hasText: 'before the drop' })).toBeVisible();

	await context.close();
});

test('unsent drafts survive reloads and stay private to the signed-in account and channel', async ({ page }) => {
	async function signIn(user: number) {
		const response = await page.request.get(`/api/me?dev_user=${user}`);
		expect(response.ok()).toBeTruthy();
	}
	await signIn(0);
	const created = await page.request.post('/api/servers', { data: { name: `Drafts ${Date.now()}` } });
	expect(created.ok()).toBeTruthy();
	const server = await created.json();
	const channel = await page.request.post(`/api/servers/${server.id}/channels`, {
		data: { name: 'side-room', type: 'text' }
	});
	expect(channel.ok()).toBeTruthy();

	const input = page.locator('textarea.message-input');
	const account = page.locator('.user-panel-name');
	const heading = page.locator('.chat-header .channel-name');
	await page.goto(`/servers/${server.id}`);
	await expect(account).toHaveText('Dev');
	await expect(heading).toHaveText('general');
	await input.fill('unfinished in general');
	await page.reload();
	await expect(input).toHaveValue('unfinished in general');

	await page.locator('button.channel', { hasText: 'side-room' }).click();
	await expect(heading).toHaveText('side-room');
	await expect(input).toHaveValue('');
	await input.fill('private draft for side room');
	await page.reload();
	await expect(input).toHaveValue('private draft for side room');

	// Swap the session cookie in the same browser storage and reload the
	// same URL. A channel-only draft key would expose the previous user's text.
	await signIn(1);
	await page.reload();
	await expect(account).toHaveText('Alice');
	await expect(heading).toHaveText('side-room');
	await expect(input).toHaveValue('');
	await input.fill('another account, same room');
	await page.reload();
	await expect(input).toHaveValue('another account, same room');

	await signIn(0);
	await page.reload();
	await expect(account).toHaveText('Dev');
	await expect(input).toHaveValue('private draft for side room');
	await page.locator('button.channel', { hasText: 'general' }).click();
	await expect(heading).toHaveText('general');
	await expect(input).toHaveValue('unfinished in general');

	// Only an unsent draft should return on the next load.
	await input.press('Enter');
	const sent = page.locator('.message-content', { hasText: 'unfinished in general' });
	await expect(sent).toHaveCount(1);
	await page.reload();
	await expect(sent).toHaveCount(1);
	await expect(input).toHaveValue('');
});
