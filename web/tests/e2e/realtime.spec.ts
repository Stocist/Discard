import { expect, test as base, type Page, type WebSocketRoute } from '@playwright/test';
import { mediaContext } from './media';

// Two independent browser sessions for the same account. Only the actor ever
// joins voice. The other device must see the roster without capturing audio.
const test = base.extend<{ actor: Page }>({
	actor: async ({ browser, page }, use) => {
		const context = await mediaContext(browser);
		try {
			const actor = await context.newPage();
			for (const device of [actor, page]) {
				expect((await device.request.get('/api/me?dev_user=0')).ok()).toBeTruthy();
			}
			await use(actor);
		} finally {
			await context.close();
		}
	}
});

test.use({ serviceWorkers: 'block' });

const header = (page: Page) => page.locator('.chat-header .channel-name');
const channel = (page: Page, name: string) => page.locator('button.channel', { hasText: name });
const message = (page: Page, text: string) => page.locator('.message-content', { hasText: text });

async function openServer(actor: Page, watcher: Page) {
	const response = await actor.request.post('/api/servers', { data: { name: `Live ${Date.now()}` } });
	expect(response.ok()).toBeTruthy();
	const server = await response.json();
	for (const device of [actor, watcher]) {
		await device.goto(`/servers/${server.id}`);
		await expect(header(device)).toHaveText('general');
	}
}

async function createChannel(actor: Page, name: string, voice = false) {
	await actor.getByTitle(voice ? 'Create Voice Channel' : 'Create Channel', { exact: true }).click();
	const input = actor.getByPlaceholder(voice ? 'new-voice-channel' : 'new-channel', { exact: true });
	await input.fill(name);
	await input.press('Enter');
	await expect(channel(actor, name)).toHaveCount(1);
	if (!voice) await expect(header(actor)).toHaveText(name);
}

async function send(page: Page, text: string) {
	const input = page.locator('textarea.message-input');
	await input.fill(text);
	await input.press('Enter');
	await expect(message(page, text)).toHaveCount(1);
}

test('a new server appears on a second device still on the welcome page', async ({ actor, page }) => {
	// Dev users auto-join every existing server. Simulate an empty account on
	// first load only. Creation and all subsequent fetches use the real API.
	await page.route('**/api/servers', route => route.fulfill({ json: [] }));
	await page.goto('/');
	await expect(page.locator('.welcome')).toBeVisible();
	await page.unroute('**/api/servers');

	const name = `New server ${Date.now()}`;
	await actor.goto('/');
	await actor.getByTitle('Create Server').click();
	await actor.getByPlaceholder('Server name').fill(name);
	await actor.getByRole('button', { name: 'Create', exact: true }).click();
	for (const device of [actor, page]) {
		await expect(device.getByTitle(name, { exact: true })).toBeVisible();
	}
	await page.getByTitle(name, { exact: true }).click();
	await expect(page.locator('.server-header h2')).toHaveText(name);
	await expect(header(page)).toHaveText('general');
});

test('channel changes propagate and deleting the active channel restores live chat', async ({ actor, page }) => {
	await openServer(actor, page);
	const general = page.url();
	await createChannel(actor, 'updates');
	await expect(channel(page, 'updates')).toBeVisible();
	await expect(page).toHaveURL(general);
	await channel(page, 'updates').click();
	await expect(header(page)).toHaveText('updates');

	await channel(actor, 'updates').click({ button: 'right' });
	await actor.getByRole('button', { name: 'Edit Channel' }).click();
	await actor.locator('.rename-input').fill('announcements');
	await actor.getByRole('button', { name: 'Save', exact: true }).click();
	await expect(header(page)).toHaveText('announcements');
	await expect(channel(page, 'announcements')).toHaveCount(1);
	await expect(channel(page, 'updates')).toHaveCount(0);
	await expect(page.locator('textarea.message-input')).toHaveAttribute('placeholder', 'Message #announcements');

	await channel(actor, 'announcements').click({ button: 'right' });
	await actor.locator('.context-menu').getByRole('button', { name: 'Delete Channel' }).click();
	await actor.locator('.modal-dialog').getByRole('button', { name: 'Delete' }).click();
	for (const device of [actor, page]) {
		await expect(device).toHaveURL(general);
		await expect(header(device)).toHaveText('general');
		await expect(channel(device, 'announcements')).toHaveCount(0);
	}
	await send(actor, 'back in general');
	await expect(message(page, 'back in general')).toHaveCount(1);
	await send(page, 'received');
	await expect(message(actor, 'received')).toHaveCount(1);
});

test('the idle device sees voice join and leave without opening its microphone', async ({ actor, page }) => {
	let requests = 0;
	await page.exposeFunction('reportMicRequest', () => { requests++; });
	await page.addInitScript(() => {
		MediaDevices.prototype.getUserMedia = async () => {
			await (window as unknown as { reportMicRequest(): Promise<void> }).reportMicRequest();
			throw new Error('Idle device must not capture audio');
		};
	});
	await openServer(actor, page);
	await createChannel(actor, 'lounge', true);
	await expect(channel(page, 'lounge')).toBeVisible();
	await channel(actor, 'lounge').click();
	await expect(actor.locator('.voice-label')).toHaveText('Voice Connected', { timeout: 20_000 });
	const roster = page.locator('.voice-participant-inline');
	await expect(roster).toHaveCount(1);
	await expect(roster.locator('.voice-inline-name')).toHaveText('Dev');
	await expect(page.locator('.voice-panel')).toHaveCount(0);
	await expect(roster.getByText('Connected elsewhere')).toBeVisible();
	await actor.getByTitle('Mute', { exact: true }).click();
	await expect(roster.getByLabel('Muted')).toBeVisible();
	await actor.getByTitle('Unmute', { exact: true }).click();
	await expect(roster.getByLabel('Muted')).toHaveCount(0);
	await actor.getByTitle('Deafen', { exact: true }).click();
	await expect(roster.getByLabel('Deafened')).toBeVisible();
	await actor.getByTitle('Disconnect').click();
	await expect(roster).toHaveCount(0);
	expect(requests).toBe(0);
});

test('reconnecting restores channel changes missed while the socket was down', async ({ actor, page }) => {
	let socket: WebSocketRoute | undefined;
	let offline = false;
	await page.routeWebSocket('**/api/ws', async route => {
		if (offline) return route.close();
		socket = route;
		route.connectToServer();
	});
	await openServer(actor, page);
	await send(page, 'before disconnect');
	await expect(message(actor, 'before disconnect')).toBeVisible();
	offline = true;
	await socket!.close();
	await createChannel(actor, 'missed-update');
	await expect(channel(page, 'missed-update')).toHaveCount(0);
	offline = false;
	await expect(channel(page, 'missed-update')).toBeVisible({ timeout: 15_000 });
	await expect(header(page)).toHaveText('general');
});

test('an apparently open socket that stopped receiving data is replaced after going online', async ({ actor, page }) => {
	let current: WebSocketRoute | undefined;
	let stranded: WebSocketRoute | undefined;
	let missedMessage = false;
	let subscribedAgain = false;
	await page.routeWebSocket('**/api/ws', route => {
		current = route;
		const server = route.connectToServer();
		server.onMessage(data => {
			const frame = JSON.parse(data.toString());
			// Simulate a tailnet interruption without sending a close event.
			// Even after the network returns, the old socket loses every
			// incoming frame, including replies to the app's heartbeat.
			if (route === stranded) {
				if (frame.type === 'message' && frame.message.content === 'during outage') missedMessage = true;
				return;
			}
			if (stranded && frame.type === 'subscribed') subscribedAgain = true;
			route.send(data);
		});
	});
	await openServer(actor, page);
	await send(page, 'before outage');
	await expect(message(actor, 'before outage')).toBeVisible();
	const draft = page.locator('textarea.message-input');
	await draft.fill('unsent draft');
	stranded = current;
	await send(actor, 'during outage');
	await expect.poll(() => missedMessage).toBe(true);
	await createChannel(actor, 'new-while-offline', true);
	await expect(message(page, 'during outage')).toHaveCount(0);
	await expect(channel(page, 'new-while-offline')).toHaveCount(0);

	await page.evaluate(() => window.dispatchEvent(new Event('online')));
	const timeout = 15_000;
	await Promise.all([
		expect.poll(() => subscribedAgain, { timeout }).toBe(true),
		expect(message(page, 'during outage')).toHaveCount(1, { timeout }),
		expect(channel(page, 'new-while-offline')).toBeVisible({ timeout })
	]);
	await expect(draft).toHaveValue('unsent draft');
	await send(actor, 'after outage');
	await expect(message(page, 'after outage')).toHaveCount(1);
	await draft.press('Enter');
	await expect(message(actor, 'unsent draft')).toHaveCount(1);
});

test('unread badges and read state sync without leaking other channels into chat', async ({ actor, page, browser }) => {
	await openServer(actor, page);
	await createChannel(actor, 'side-room');
	await expect(channel(page, 'side-room')).toBeVisible();
	const friend = await browser.newPage({ ignoreHTTPSErrors: true });
	try {
		await friend.goto('/api/me?dev_user=1');
		await friend.goto(actor.url());
		await expect(header(friend)).toHaveText('side-room');
		const badge = (p: Page) => channel(p, 'side-room').locator('.unread-badge');
		await send(actor, 'from my other device');
		await expect(message(friend, 'from my other device')).toBeVisible();
		await expect(badge(page)).toHaveCount(0);
		await channel(actor, 'general').click();
		await expect(header(actor)).toHaveText('general');
		await send(friend, 'new message in side room');
		for (const device of [actor, page]) {
			await expect(badge(device)).toHaveText('1');
			await expect(message(device, 'new message in side room')).toHaveCount(0);
			await expect(message(device, 'from my other device')).toHaveCount(0);
		}
		await channel(page, 'side-room').click();
		await expect(message(page, 'new message in side room')).toBeVisible();
		await expect(badge(page)).toHaveCount(0);
		await expect(badge(actor)).toHaveCount(0);
		await expect(header(actor)).toHaveText('general');
	} finally {
		await friend.close();
	}
});

test('closing a call window clears voice presence in a different session', async ({ actor, page }) => {
	await openServer(actor, page);
	await createChannel(actor, 'drop-test', true);
	await channel(actor, 'drop-test').click();
	await expect(actor.locator('.voice-label')).toHaveText('Voice Connected', { timeout: 20_000 });
	const roster = page.locator('.voice-participant-inline');
	await expect(roster).toHaveCount(1);
	await actor.close();
	await expect(roster).toHaveCount(0, { timeout: 11_000 });
});

test('deleting the last text channel keeps the sidebar usable on both devices', async ({ actor, page }) => {
	await openServer(actor, page);
	await channel(actor, 'general').click({ button: 'right' });
	await actor.locator('.context-menu').getByRole('button', { name: 'Delete Channel' }).click();
	await actor.locator('.modal-dialog').getByRole('button', { name: 'Delete' }).click();
	for (const device of [actor, page]) {
		await expect(device.getByText('No text channels yet.')).toBeVisible();
		await expect(device.getByTitle('Create Channel', { exact: true })).toBeVisible();
	}
	await createChannel(actor, 'restored');
	await expect(header(page)).toHaveText('restored');
});
