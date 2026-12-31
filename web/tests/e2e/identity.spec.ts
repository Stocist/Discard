import { expect, test } from '@playwright/test';
import { mediaContext } from './media';

type ObservedWindow = Window & { appSocket?: WebSocket };

for (const restore of [false, true]) {
	test(`a different account on ${restore ? 'back/forward restoration' : 'reconnect'} gets a clean session`, async ({ browser }) => {
		const context = await mediaContext(browser);
		try {
			// Preserve only event names across the expected full navigation.
			await context.addInitScript(() => {
				const record = (name: string) => {
					const events = JSON.parse(sessionStorage.getItem('test:events') ?? '[]');
					sessionStorage.setItem('test:events', JSON.stringify([...events, name]));
				};
				const NativeSocket = WebSocket;
				window.WebSocket = class extends NativeSocket {
					constructor(url: string | URL, protocols?: string | string[]) {
						super(url, protocols);
						if (!String(url).includes('/api/ws')) return;
						(window as ObservedWindow).appSocket = this;
						this.addEventListener('message', ({ data }) => {
							if (JSON.parse(data).type === 'identity_changed') record('identity_changed');
						});
					}
					override send(data: Parameters<WebSocket['send']>[0]) {
						if (this.url.includes('/api/ws') && typeof data === 'string') {
							record(JSON.parse(data).type);
						}
						super.send(data);
					}
				};
				const acquire = MediaDevices.prototype.getUserMedia;
				MediaDevices.prototype.getUserMedia = function (constraints) {
					record('capture');
					return acquire.call(this, constraints);
				};
			});
			const page = await context.newPage();
			const oldUser = await (await page.request.get(`/api/me?dev_user=${restore ? 3 : 2}`)).json();
			const server = await (await page.request.post('/api/servers', {
				data: { name: `Reconnect ${Date.now()}` }
			})).json();
			const channel = await page.request.post(`/api/servers/${server.id}/channels`, {
				data: { name: 'Identity test', type: 'voice' }
			});
			expect(channel.ok()).toBeTruthy();
			await page.goto(`/servers/${server.id}`);
			const account = page.locator('.user-panel-name');
			const draft = page.locator('textarea.message-input');
			await expect(account).toHaveText(oldUser.display_name);
			await page.locator('button.voice-channel', { hasText: 'Identity test' }).click();
			await expect(page.locator('.voice-label')).toHaveText('Voice Connected', { timeout: 20_000 });
			await draft.fill('private draft');
			const oldDraft = `discard:draft:${oldUser.id}:${page.url().split('/').at(-1)}`;
			await expect.poll(() => page.evaluate(key => sessionStorage.getItem(key), oldDraft)).toBe('private draft');

			// The dev cookie changes without reloading the signed-in document.
			const nextUser = await (await page.request.get(`/api/me?dev_user=${restore ? 2 : 3}`)).json();
			expect(nextUser.id).not.toBe(oldUser.id);
			await page.evaluate(persisted => {
				if (persisted) {
					window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true }));
					sessionStorage.setItem('test:events', '[]');
					window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }));
				} else {
					sessionStorage.setItem('test:events', '[]');
					(window as ObservedWindow).appSocket!.close();
				}
			}, restore);
			await expect(account).toHaveText(nextUser.display_name, { timeout: 15_000 });
			await expect(draft).toHaveValue('');
			const result = await page.evaluate(key => ({
				events: JSON.parse(sessionStorage.getItem('test:events') ?? '[]'),
				oldDraft: sessionStorage.getItem(key),
				rejoin: sessionStorage.getItem('discard:rejoin')
			}), oldDraft);
			expect(result.events.slice(0, 3)).toEqual(['session_hello', 'identity_changed', 'session_hello']);
			expect(result.events).not.toContain('voice_resume');
			expect(result.events).not.toContain('voice_join');
			expect(result.events).not.toContain('capture');
			expect(result.oldDraft).toBeNull();
			expect(result.rejoin).toBeNull();
			// On identity change the app opens the new account's first server,
			// which can already contain messages from an earlier run.
			const text = `from the new account ${server.id}`;
			await draft.fill(text);
			await draft.press('Enter');
			const sent = page.locator('.message-content', { hasText: text });
			await expect(sent).toHaveCount(1);
			await expect(sent).toBeVisible();
		} finally {
			await context.close();
		}
	});
}
