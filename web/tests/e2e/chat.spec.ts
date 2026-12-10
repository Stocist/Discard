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
