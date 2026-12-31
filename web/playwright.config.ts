import { defineConfig } from '@playwright/test';

// The extra engines need their own Playwright downloads and a WebRTC-enabled
// WebKit build (e.g. macOS). Keep the default command Chromium-only.
export default defineConfig({
	testDir: './tests/e2e',
	timeout: 60_000,
	fullyParallel: false,
	// The tests share the same few dev users and their call state.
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
					args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream', '--mute-audio']
				}
			}
		},
		...(process.env.E2E_BROWSERS === 'all' ? [
			{
				name: 'firefox',
				use: {
					browserName: 'firefox' as const,
					launchOptions: {
						firefoxUserPrefs: {
							'media.navigator.streams.fake': true,
							'media.cubeb.force_mock_context': true,
							'media.volume_scale': '0.0'
						}
					}
				}
			},
			{ name: 'webkit', use: { browserName: 'webkit' as const } }
		] : [])
	]
});
