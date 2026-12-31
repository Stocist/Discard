import { expect, test, type Browser, type Locator, type Page } from '@playwright/test';

// Playwright needs to see the requests we intercept for the dev-only membership rules.
test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, serviceWorkers: 'block' });

const SMALL_PHONE = { width: 375, height: 667 };

type TestServer = { id: string; name: string; invite_code: string };

// Creates a server as the signed-in user and opens its first channel.
async function openNewServer(page: Page): Promise<TestServer> {
	await page.goto('/api/me?dev_user=2');
	const response = await page.request.post('/api/servers', { data: { name: `Phone E2E ${Date.now()}` } });
	expect(response.ok()).toBeTruthy();
	const server = await response.json();
	await page.goto(`/servers/${server.id}`);
	await expect(page.locator('textarea.message-input')).toBeVisible();
	return server;
}

async function openSidebar(page: Page) {
	await page.getByRole('button', { name: 'Open sidebar' }).tap();
	// Wait for the slide to finish, so that positions can be measured.
	await expect.poll(() => page.locator('.server-bar').evaluate((el) => el.getBoundingClientRect().left)).toBe(0);
}

async function box(locator: Locator) {
	const found = await locator.boundingBox();
	expect(found).not.toBeNull();
	return found!;
}

// The element is completely on the screen and nothing is drawn over its centre.
async function expectReachable(locator: Locator) {
	await expect(locator).toBeInViewport({ ratio: 1 });
	const uncovered = await locator.evaluate((el) => {
		const rect = el.getBoundingClientRect();
		const top = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
		return el.contains(top);
	});
	expect(uncovered, `${locator} should not be covered`).toBe(true);
}

async function expectCentred(page: Page, dialog: Locator) {
	await expectReachable(dialog);
	const { x, y, width, height } = await box(dialog);
	const screen = page.viewportSize()!;
	expect(Math.abs(x + width / 2 - screen.width / 2)).toBeLessThanOrEqual(1);
	expect(Math.abs(y + height / 2 - screen.height / 2)).toBeLessThanOrEqual(1);
}

async function expectNoSidewaysScroll(page: Page) {
	expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(0);
}

async function serverOwnedBySomeoneElse(browser: Browser): Promise<TestServer> {
	const context = await browser.newContext({ ignoreHTTPSErrors: true });
	await context.request.get('/api/me?dev_user=3');
	const response = await context.request.post('/api/servers', { data: { name: `Invite E2E ${Date.now()}` } });
	expect(response.ok()).toBeTruthy();
	const server = await response.json();
	await context.close();
	return server;
}

test('a phone user can join a server with an invite code', async ({ page, browser }) => {
	await openNewServer(page);
	const invited = await serverOwnedBySomeoneElse(browser);
	await openSidebar(page);
	await page.getByTitle('Join Server').tap();

	const dialog = page.locator('.modal', { hasText: 'Join a Server' });
	const code = dialog.getByPlaceholder('Enter invite code');
	const submit = dialog.getByRole('button', { name: 'Join Server' });
	await expectCentred(page, dialog);
	await expectReachable(code);
	await expectReachable(submit);
	await expectReachable(dialog.getByRole('button', { name: 'Cancel' }));

	await code.tap();
	await expect(code).toBeFocused();
	await code.fill('not-a-real-code');
	await submit.tap();
	await expect(dialog.getByText('Invalid invite code.')).toBeVisible();

	// Dev mode adds its test users to every server on each request, so the real
	// endpoint can only say "already a member". Answer as it does for a newcomer.
	let sent: unknown;
	await page.route('**/api/servers/join', async (route) => {
		sent = route.request().postDataJSON();
		await route.fulfill({ status: 201, json: invited });
	});
	await code.fill(invited.invite_code);
	await submit.tap();
	await expect(page).toHaveURL(new RegExp(`/servers/${invited.id}/channels/`));
	expect(sent).toEqual({ invite_code: invited.invite_code });
	await expect(dialog).toHaveCount(0);
	await expect(page.locator('.sidebar-backdrop')).toHaveCount(0);
});

test('dialogs opened from the server bar are centred and usable', async ({ page }) => {
	const server = await openNewServer(page);
	await openSidebar(page);

	await page.getByTitle('Create Server').click();
	const create = page.locator('.modal', { hasText: 'Create a Server' });
	await expectCentred(page, create);
	await expectReachable(create.getByPlaceholder('Server name'));
	await create.getByRole('button', { name: 'Cancel' }).click();

	await page.getByTitle('Direct Messages').click();
	await expectCentred(page, page.locator('.dm-panel'));
	await page.locator('.dm-panel .close-btn').click();
	await expect(page.locator('.dm-panel')).toHaveCount(0);

	await page.getByTitle(server.name).click({ button: 'right' });
	const menuItem = page.locator('.context-item', { hasText: 'Delete Server' });
	await expectReachable(menuItem);
	await menuItem.click();
	const remove = page.locator('.modal', { hasText: 'Are you sure you want to delete' });
	await expectCentred(page, remove);
	await expectReachable(remove.getByRole('button', { name: 'Delete Server' }));
	await expectReachable(remove.getByRole('button', { name: 'Cancel' }));
});

test('dialogs taller or wider than a small phone still fit', async ({ page }) => {
	await page.setViewportSize(SMALL_PHONE);
	await openNewServer(page);
	await openSidebar(page);

	await page.getByTitle('Server Settings').click();
	const settings = page.locator('.modal', { hasText: 'Server Settings' });
	await settings.getByRole('button', { name: 'Regenerate' }).click();
	await settings.getByRole('button', { name: 'Delete Server' }).click();
	await expectCentred(page, settings);
	const lastButton = settings.getByRole('button', { name: 'Yes, Delete Server' });
	await lastButton.scrollIntoViewIfNeeded();
	await expectReachable(lastButton);
	const heading = settings.getByRole('heading', { name: 'Server Settings' });
	await heading.scrollIntoViewIfNeeded();
	await expectReachable(heading);

	// Picking an icon opens the cropper on top.
	const picture = await page.screenshot();
	await settings.locator('input[type=file]').setInputFiles({ name: 'icon.png', mimeType: 'image/png', buffer: picture });
	const cropper = page.locator('.cropper-modal');
	await expectCentred(page, cropper);
	const dialogBox = await box(cropper);
	const canvasBox = await box(cropper.locator('canvas'));
	expect(canvasBox.x).toBeGreaterThanOrEqual(dialogBox.x);
	expect(canvasBox.x + canvasBox.width).toBeLessThanOrEqual(dialogBox.x + dialogBox.width);
	await expectReachable(cropper.locator('.zoom-slider'));
	await expectReachable(cropper.getByRole('button', { name: 'Save' }));
});

test('the sidebar stays out of the way until opened, and can be closed', async ({ page }) => {
	// The server list must be able to scroll without moving Create or Join off-screen.
	await page.route('**/api/servers', async (route) => {
		if (route.request().method() !== 'GET') return route.continue();
		const servers: TestServer[] = await (await route.fetch()).json();
		const extras = Array.from({ length: 20 }, (_, i) => ({ ...servers[0], id: `extra-${i}` }));
		await route.fulfill({ json: [...servers, ...extras] });
	});
	await openNewServer(page);
	const parts = [page.locator('.server-bar'), page.locator('.channel-sidebar')];
	const expectClosed = async () => {
		await expect(page.locator('.sidebar-backdrop')).toHaveCount(0);
		for (const part of parts) {
			await expect.poll(() => part.evaluate((el) => el.getBoundingClientRect().right)).toBeLessThanOrEqual(0);
		}
		// The chat has the whole width to itself.
		const chat = await box(page.locator('.chat-view'));
		expect(chat.x).toBe(0);
		expect(chat.width).toBe(page.viewportSize()!.width);
	};
	await expectClosed();

	await openSidebar(page);
	await page.setViewportSize({ width: 320, height: 568 });
	for (const part of parts) await expect(part).toBeInViewport({ ratio: 1 });
	await expect(page.locator('.sidebar-backdrop')).toBeVisible();
	await expectReachable(page.getByTitle('Create Server'));
	await expectReachable(page.getByTitle('Join Server'));
	await expectReachable(page.locator('.server-header h2'));
	await expectReachable(page.getByTitle('Server Settings'));
	await expectReachable(page.locator('.user-panel'));
	const close = page.getByRole('button', { name: 'Close sidebar' });
	await expectReachable(close);
	await close.tap();
	await expectClosed();

	await openSidebar(page);
	const { width, height } = page.viewportSize()!;
	await page.locator('.sidebar-backdrop').click({ position: { x: width - 20, y: height / 2 } });
	await expectClosed();
});

test('the chat header and message box are fully visible on a phone', async ({ page }) => {
	await openNewServer(page);
	const menuButton = await box(page.getByRole('button', { name: 'Open sidebar' }));
	const title = await box(page.locator('.chat-header .hash'));
	expect(title.x).toBeGreaterThanOrEqual(menuButton.x + menuButton.width);
	await expectReachable(page.locator('.chat-header .channel-name'));

	const input = page.locator('textarea.message-input');
	await expectReachable(input);
	// Under 16px, iOS zooms the page in when the field gets focus.
	expect(await input.evaluate((el) => parseFloat(getComputedStyle(el).fontSize))).toBeGreaterThanOrEqual(16);
	await input.fill(`https://example.com/${'long'.repeat(40)}`);
	await input.press('Enter');
	await expect(page.locator('.message-content')).toBeVisible();
	await expectNoSidewaysScroll(page);

	// Android's install offer must not sit on top of the message box.
	await page.evaluate(() => window.dispatchEvent(new Event('beforeinstallprompt')));
	await expectReachable(page.locator('.install-banner'));
	await expectReachable(input);
});

test('the welcome and login pages fit a small phone', async ({ page }) => {
	const compact = { width: 320, height: 568 };
	await page.setViewportSize(compact);
	await page.goto('/api/me?dev_user=2');
	await page.route('**/api/servers', (route) => route.fulfill({ json: [] }));
	await page.goto('/');
	const join = page.locator('.join-section');
	await expect(join).toBeInViewport({ ratio: 1 });
	const { x, width } = await box(join);
	expect(Math.abs(x + width / 2 - compact.width / 2)).toBeLessThanOrEqual(1);
	const code = join.getByPlaceholder('Enter invite code');
	await expectReachable(code);
	await code.tap();
	await expect(code).toBeFocused();
	await expectReachable(join.getByRole('button', { name: 'Join' }));

	await page.route('**/api/tailscale/status', (route) =>
		route.fulfill({ json: { on_tailscale: false, authenticated: false } })
	);
	await page.goto('/login');
	await page.getByRole('button', { name: /setup instructions/ }).click();
	// The instructions are longer than the screen, so a swipe has to reach the end.
	const lastStep = page.locator('.step').last();
	await expect(lastStep).not.toBeInViewport();
	await page.mouse.move(compact.width / 2, compact.height / 2);
	await page.mouse.wheel(0, 3000);
	await expect(lastStep).toBeInViewport({ ratio: 1 });
	await expectNoSidewaysScroll(page);
});
