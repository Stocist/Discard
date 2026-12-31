import { expect, test, type Browser, type BrowserContext, type Page } from '@playwright/test';
import { mediaContext, startShare } from './media';

interface CallActivity {
	socket?: WebSocket;
	captures: string[];
	micEnabledAtAttach: boolean[];
	mics: MediaStreamTrack[];
	pcs: RTCPeerConnection[];
	offers: number[];
	resumes: number;
	dropAnswer: boolean;
}

type CallWindow = Window & { activity: CallActivity };

async function countingContext(browser: Browser): Promise<BrowserContext> {
	const context = await mediaContext(browser);
	await context.addInitScript(() => {
		const activity: CallActivity = {
			captures: [], micEnabledAtAttach: [], mics: [], pcs: [], offers: [], resumes: 0, dropAnswer: false
		};
		(window as unknown as CallWindow).activity = activity;
		const getUserMedia = MediaDevices.prototype.getUserMedia;
		MediaDevices.prototype.getUserMedia = async function (constraints) {
			if (constraints?.audio) activity.captures.push('microphone');
			if (constraints?.video) activity.captures.push('camera');
			const stream = await getUserMedia.call(this, constraints);
			activity.mics.push(...stream.getAudioTracks());
			return stream;
		};
		const display = MediaDevices.prototype.getDisplayMedia;
		MediaDevices.prototype.getDisplayMedia = function (constraints) {
			activity.captures.push('screen');
			return display.call(this, constraints);
		};
		const replace = RTCRtpSender.prototype.replaceTrack;
		RTCRtpSender.prototype.replaceTrack = function (track) {
			if (track && activity.mics.includes(track)) activity.micEnabledAtAttach.push(track.enabled);
			return replace.call(this, track);
		};
		window.RTCPeerConnection = class extends RTCPeerConnection {
			constructor(configuration?: RTCConfiguration) {
				super(configuration);
				activity.pcs.push(this);
			}
		};
		window.WebSocket = class extends WebSocket {
			constructor(url: string | URL, protocols?: string | string[]) {
				super(url, protocols);
				if (!String(url).includes('/api/ws')) return;
				activity.socket = this;
				this.addEventListener('message', ({ data }) => {
					const msg = JSON.parse(data);
					if (msg.type === 'voice_offer') activity.offers.push(msg.offer_id);
					if (msg.type === 'voice_resumed') activity.resumes++;
				});
			}
			override send(data: Parameters<WebSocket['send']>[0]) {
				if (activity.dropAnswer && this.url.includes('/api/ws') &&
					typeof data === 'string' && JSON.parse(data).type === 'voice_answer') {
					activity.dropAnswer = false;
					this.close();
					return;
				}
				super.send(data);
			}
		};
	});
	return context;
}

async function activity(page: Page) {
	return page.evaluate(async () => {
		const { captures, micEnabledAtAttach, mics, pcs, offers, resumes } = (window as unknown as CallWindow).activity;
		const pc = pcs.at(-1);
		let received = 0;
		if (pc?.connectionState === 'connected') {
			const stats = await pc.getStats();
			stats.forEach(s => {
				if (s.type === 'inbound-rtp' && s.kind === 'audio') received += s.bytesReceived;
			});
		}
		return {
			captures, micEnabledAtAttach,
			mics: mics.map(t => t.readyState), connections: pcs.map(c => c.connectionState),
			micEnabled: mics.map(t => t.enabled),
			originalMicAttached: !!mics[0] && pcs[0]?.getSenders().some(sender => sender.track === mics[0]),
			offers, resumes, received
		};
	});
}

async function newServer(context: BrowserContext) {
	await context.request.get('/api/me?dev_user=0');
	const response = await context.request.post('/api/servers', { data: { name: `Tab E2E ${Date.now()}` } });
	expect(response.ok()).toBeTruthy();
	const server = await response.json();
	const channel = await context.request.post(`/api/servers/${server.id}/channels`, {
		data: { name: 'Tab Test', type: 'voice' }
	});
	expect(channel.ok()).toBeTruthy();
	return server.id as string;
}

async function openServer(context: BrowserContext, devUser: number, serverId: string) {
	const page = await context.newPage();
	await page.goto(`/api/me?dev_user=${devUser}`);
	await page.goto(`/servers/${serverId}`);
	await expect(page.locator('button.voice-channel', { hasText: 'Tab Test' })).toBeVisible();
	return page;
}

async function joinVoice(page: Page, move = false) {
	await page.locator('button.voice-channel', { hasText: 'Tab Test' }).click();
	if (move) {
		await expect(page.getByRole('dialog', { name: 'Move voice here?' })).toBeVisible();
		await page.getByRole('button', { name: 'Move call here' }).click();
	}
	await expect(page.locator('.voice-panel')).toBeVisible();
	await expect.poll(() => activity(page), { timeout: 20_000 }).toMatchObject({ connections: ['connected'] });
}

async function expectAudio(page: Page, before = 0) {
	await expect.poll(async () => (await activity(page)).received, { timeout: 20_000 }).toBeGreaterThan(before);
}

test('another device takes over a call without opening the idle microphone or losing audio', async ({ browser }) => {
	const laptop = await countingContext(browser);
	const phone = await countingContext(browser);
	const friend = await countingContext(browser);
	const id = await newServer(laptop);
	const first = await openServer(laptop, 0, id);
	const second = await openServer(phone, 0, id);
	const other = await openServer(friend, 1, id);
	await joinVoice(first);
	await joinVoice(other);
	await expectAudio(first);
	await expectAudio(other);
	expect(await activity(second)).toMatchObject({ mics: [], connections: [], offers: [] });

	await second.locator('button.voice-channel', { hasText: 'Tab Test' }).click();
	await second.getByRole('button', { name: 'Cancel', exact: true }).click();
	expect(await activity(first)).toMatchObject({ mics: ['live'], connections: ['connected'] });
	expect(await activity(second)).toMatchObject({ mics: [], connections: [] });
	await joinVoice(second, true);
	await expect(first.getByRole('dialog', { name: 'You joined voice on another device' })).toBeVisible();
	await first.getByRole('button', { name: 'Got it' }).click();
	await expect(first.locator('.voice-panel')).toHaveCount(0);
	await expect.poll(() => activity(first)).toMatchObject({ mics: ['ended'], connections: ['closed'] });
	await expectAudio(second);
	const afterSwitch = (await activity(other)).received;
	await expectAudio(other, afterSwitch);

	// Closing the replaced tab must not tear down its successor's microphone.
	await laptop.close();
	await expectAudio(other, (await activity(other)).received);
	expect(await activity(second)).toMatchObject({ mics: ['live'], connections: ['connected'] });
	await second.getByTitle('Disconnect').click();
	await other.getByTitle('Disconnect').click();
	await phone.close();
	await friend.close();
});

test('reconnecting replays a lost answer and keeps the same microphone and peer connection', async ({ browser }) => {
	const firstContext = await countingContext(browser);
	const otherContext = await countingContext(browser);
	const id = await newServer(firstContext);
	const first = await openServer(firstContext, 0, id);
	const other = await openServer(otherContext, 1, id);
	await joinVoice(first);
	await first.evaluate(() => { (window as unknown as CallWindow).activity.dropAnswer = true; });
	await joinVoice(other);
	// The other user joining forces the first to renegotiate. Lose its answer
	// so the server must replay the pending offer to the replacement socket.
	await expect.poll(() => activity(first), { timeout: 15_000 }).toMatchObject({
		mics: ['live'], connections: ['connected'], offers: [1, 2, 2], resumes: 1
	});
	await expectAudio(first, (await activity(first)).received);
	await expectAudio(other, (await activity(other)).received);
	// A subsequent offer proves the server accepted the replayed answer.
	await other.locator('button[title="Disconnect"]').click();
	await expect.poll(() => activity(first), { timeout: 15_000 }).toMatchObject({ offers: [1, 2, 2, 3] });
	await first.getByTitle('Disconnect').click();
	await firstContext.close();
	await otherContext.close();
});

test('a muted and deafened call resumes on the same peer and microphone after a socket drop', async ({ browser }) => {
	const caller = await countingContext(browser);
	const friend = await countingContext(browser);
	try {
		const server = await newServer(caller);
		const first = await openServer(caller, 0, server);
		const other = await openServer(friend, 1, server);
		await joinVoice(first);
		await joinVoice(other);
		await Promise.all([expectAudio(first), expectAudio(other)]);

		const roster = other.locator('.voice-participant-inline', { hasText: /dev/i });
		await first.getByTitle('Mute', { exact: true }).click();
		await first.getByTitle('Deafen', { exact: true }).click();
		await expect(roster.getByLabel('Muted')).toBeVisible();
		await expect(roster.getByLabel('Deafened')).toBeVisible();
		expect(await activity(first)).toMatchObject({ micEnabled: [false], resumes: 0 });

		// Drop signalling only. The media connection and its disabled track
		// must survive without a fresh join or another microphone request.
		await first.evaluate(() => {
			const { socket } = (window as unknown as CallWindow).activity;
			if (socket?.readyState !== WebSocket.OPEN) throw new Error('Expected an open chat socket');
			socket.close();
		});
		await expect.poll(() => activity(first), { timeout: 15_000 }).toMatchObject({
			resumes: 1, connections: ['connected'], mics: ['live'], micEnabled: [false], originalMicAttached: true
		});
		await expect(first.getByTitle('Unmute', { exact: true })).toBeVisible();
		await expect(first.getByTitle('Undeafen', { exact: true })).toBeVisible();
		await expect(roster.getByLabel('Muted')).toBeVisible();
		await expect(roster.getByLabel('Deafened')).toBeVisible();

		await first.getByTitle('Undeafen', { exact: true }).click();
		await first.getByTitle('Unmute', { exact: true }).click();
		await expect(roster.getByLabel('Muted')).toHaveCount(0);
		await expect(roster.getByLabel('Deafened')).toHaveCount(0);
		expect(await activity(first)).toMatchObject({ micEnabled: [true], originalMicAttached: true });
		await expectAudio(first, (await activity(first)).received);
		await expectAudio(other, (await activity(other)).received);
		await first.getByTitle('Disconnect').click();
		await other.getByTitle('Disconnect').click();
	} finally {
		await Promise.all([caller.close(), friend.close()]);
	}
});

test('a microphone permission granted after takeover is released immediately', async ({ browser }) => {
	const laptop = await countingContext(browser);
	const phone = await countingContext(browser);
	const id = await newServer(laptop);
	const first = await openServer(laptop, 0, id);
	const second = await openServer(phone, 0, id);

	// Hold the microphone promise open until the old panel has disappeared.
	await first.evaluate(() => {
		const acquire = MediaDevices.prototype.getUserMedia;
		MediaDevices.prototype.getUserMedia = async function (constraints) {
			const stream = await acquire.call(this, constraints);
			await new Promise<void>(resolve => window.addEventListener('grant', () => resolve(), { once: true }));
			return stream;
		};
	});
	await first.locator('button.voice-channel', { hasText: 'Tab Test' }).click();
	await expect.poll(() => activity(first)).toMatchObject({ mics: ['live'], offers: [1] });
	await joinVoice(second, true);
	await expect(first.locator('.voice-panel')).toHaveCount(0);
	await first.evaluate(() => window.dispatchEvent(new Event('grant')));
	await expect.poll(() => activity(first)).toMatchObject({ mics: ['ended'], connections: ['closed'] });
	expect(await activity(second)).toMatchObject({ mics: ['live'], connections: ['connected'] });
	await second.getByTitle('Disconnect').click();
	await laptop.close();
	await phone.close();
});

for (const muted of [true, false]) {
	test(`reload automatically rejoins with the microphone ${muted ? 'muted' : 'unmuted'} and leaves camera and screen off`, async ({ browser }) => {
		const context = await countingContext(browser);
		try {
			const id = await newServer(context);
			const owner = await openServer(context, 0, id);
			await joinVoice(owner);
			if (muted) await owner.getByTitle('Mute', { exact: true }).click();
			await owner.getByTitle('Turn On Camera').click();
			await expect(owner.getByTitle('Turn Off Camera')).toBeVisible();
			await startShare(owner);
			expect(await activity(owner)).toMatchObject({
				captures: ['microphone', 'camera', 'screen'], micEnabled: [!muted]
			});

			// A full reload creates a fresh document, resetting all capture counters.
			// Do not click anything until the app has restored voice by itself.
			await owner.reload();
			await expect(owner.locator('.voice-label')).toHaveText('Voice Connected', { timeout: 20_000 });
			await expect(owner.getByTitle(muted ? 'Unmute' : 'Mute', { exact: true })).toBeVisible();
			await expect(owner.getByTitle('Turn On Camera')).toBeEnabled();
			await expect(owner.getByTitle('Share Screen', { exact: true })).toBeEnabled();
			expect(await activity(owner)).toMatchObject({
				captures: ['microphone'], connections: ['connected'], mics: ['live'],
				// A restored mute must be in effect before the track is first sent.
				micEnabledAtAttach: [!muted], micEnabled: [!muted], originalMicAttached: true
			});

			await owner.getByTitle('Disconnect').click();
			await expect(owner.locator('.voice-panel')).toHaveCount(0);
			await owner.reload();
			// Wait for a live chat round-trip, not just the first empty render.
			await owner.waitForFunction(() => (window as unknown as CallWindow).activity.socket?.readyState === WebSocket.OPEN);
			const input = owner.locator('textarea.message-input');
			await input.fill('still disconnected');
			await input.press('Enter');
			await expect(owner.locator('.message-content', { hasText: 'still disconnected' })).toBeVisible();
			await expect(owner.locator('.voice-panel')).toHaveCount(0);
			expect(await activity(owner)).toMatchObject({ captures: [], connections: [], offers: [] });
		} finally {
			await context.close();
		}
	});
}

test('a delayed reload cannot automatically take voice back from another tab', async ({ browser }) => {
	const context = await countingContext(browser);
	try {
		const id = await newServer(context);
		const first = await openServer(context, 0, id);
		const second = await openServer(context, 0, id);
		await joinVoice(first);
		await expect(second.getByText('Connected elsewhere', { exact: true })).toBeVisible();

		// Delay the new document's authentication so the other tab can join
		// after the old document leaves, while the reload hint is still fresh.
		await first.addInitScript(() => {
			const ready = new Promise<void>(resolve => window.addEventListener('continue-login', () => resolve(), { once: true }));
			const fetch = window.fetch.bind(window);
			window.fetch = async (input, init) => {
				const url = new URL(input instanceof Request ? input.url : input, location.href);
				if (url.pathname === '/api/me') await ready;
				return fetch(input, init);
			};
		});
		await first.reload({ waitUntil: 'domcontentloaded' });
		await expect(second.locator('.voice-participant-inline')).toHaveCount(0);
		await joinVoice(second);
		await first.evaluate(() => window.dispatchEvent(new Event('continue-login')));
		await expect(first.getByText('Connected elsewhere', { exact: true })).toBeVisible();
		await expect(first.locator('.voice-panel')).toHaveCount(0);
		await expect(first.locator('.move-dialog')).not.toBeVisible();
		expect(await activity(first)).toMatchObject({ captures: [], connections: [], offers: [] });
		await expect(second.locator('.voice-label')).toHaveText('Voice Connected');
		expect(await activity(second)).toMatchObject({ mics: ['live'], connections: ['connected'] });
		await second.getByTitle('Disconnect').click();
	} finally {
		await context.close();
	}
});

test('device presence groups tabs, while the private list identifies the actual voice owner', async ({ browser }) => {
	const computer = await countingContext(browser);
	const phone = await browser.newContext({
		ignoreHTTPSErrors: true,
		userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Version/18.0 Mobile/15E148 Safari/604.1'
	});
	const friend = await browser.newContext({ ignoreHTTPSErrors: true });
	try {
		const id = await newServer(computer);
		const first = await openServer(computer, 0, id);
		const second = await openServer(computer, 0, id);
		const mobile = await openServer(phone, 0, id);
		const observer = await openServer(friend, 1, id);
		const row = observer.locator('.member', { hasText: 'Dev' });
		await expect(row.getByRole('img', { name: 'Desktop' })).toHaveCount(1);
		await expect(row.getByRole('img', { name: 'Phone' })).toHaveCount(1);
		await observer.getByRole('button', { name: 'Connected sessions' }).click();
		await expect(observer.locator('.sessions li')).toHaveCount(1);
		await expect(observer.locator('.sessions')).not.toContainText('iPhone');

		await joinVoice(first);
		await mobile.getByRole('button', { name: 'Connected sessions' }).click();
		const panel = mobile.locator('.sessions');
		await expect(panel.locator('li')).toHaveCount(3);
		await expect(panel.locator('li', { hasText: 'This tab' })).toContainText('iPhone');
		await expect(panel.locator('li', { hasText: 'In voice' })).toHaveCount(1);
		await expect(panel.locator('li', { hasText: 'In voice' })).not.toContainText('This tab');
		await second.close();
		await expect(panel.locator('li')).toHaveCount(2);
		await expect(row.getByRole('img', { name: 'Desktop' })).toHaveCount(1);
		await panel.getByRole('button', { name: 'Disconnect voice' }).click();
		await panel.getByRole('button', { name: 'End call' }).click();
		await expect(first.locator('.voice-panel')).toHaveCount(0);
		await expect.poll(() => activity(first)).toMatchObject({ mics: ['ended'], connections: ['closed'] });
		await expect(panel.getByText('In voice')).toHaveCount(0);
		await expect(panel.locator('li')).toHaveCount(2);
		await mobile.close();
		await expect(row.getByRole('img', { name: 'Phone' })).toHaveCount(0);
		await expect(row.getByRole('img', { name: 'Desktop' })).toHaveCount(1);
	} finally {
		await Promise.all([computer.close(), phone.close(), friend.close()]);
	}
});
