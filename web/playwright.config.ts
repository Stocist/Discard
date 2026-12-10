import { defineConfig } from '@playwright/test';

export default defineConfig({
	testDir: './tests/e2e',
	timeout: 60_000,
	fullyParallel: false,
	// One file at a time: the voice tests sign in as the same few dev users, and
	// the server sends voice signalling to every connection a user has, so two
	// voice tests running side by side answer each other's offers.
	workers: 1,
	use: {
		baseURL: process.env.PLAYWRIGHT_BASE_URL ?? 'https://127.0.0.1:5173',
		ignoreHTTPSErrors: true,
		trace: 'retain-on-failure'
	},
	projects: [
		{
			name: 'chromium',
			use: {
				browserName: 'chromium',
				launchOptions: {
					args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream']
				}
			}
		}
	]
});
