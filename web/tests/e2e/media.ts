import { expect, type Browser, type Locator, type Page } from '@playwright/test';

export async function openShareDialog(page: Page) {
	await page.getByTitle('Share Screen', { exact: true }).click();
	const dialog = page.getByRole('dialog', { name: 'Share your screen', exact: true });
	await expect(dialog).toBeVisible();
	return dialog;
}

export async function startShare(page: Page, configure?: (dialog: Locator) => Promise<void>) {
	const dialog = await openShareDialog(page);
	if (configure) await configure(dialog);
	await dialog.getByRole('button', { name: 'Choose screen', exact: true }).click();
	await expect(dialog).toBeHidden();
	await expect(page.getByTitle('Stop Sharing')).toBeVisible();
}

export interface DisplayCapture {
	surface: 'browser' | 'monitor';
	withAudio: boolean;
	requests?: DisplayMediaStreamOptions[];
	requestedAudio?: boolean;
	track?: MediaStreamTrack;
}

export async function mediaContext(browser: Browser, { testPlayback = false } = {}) {
	const context = await browser.newContext({ ignoreHTTPSErrors: true });
	await context.addInitScript(({ engine, testPlayback }) => {
		// Chromium and Firefox both silence output at launch, so their playback
		// tests can exercise real element controls. WebKit needs a permanent
		// output guard even if the app subsequently unmutes a remote stream.
		const media = HTMLMediaElement.prototype;
		if (engine === 'webkit') {
			const muted = Object.getOwnPropertyDescriptor(media, 'muted')!;
			Object.defineProperty(HTMLAudioElement.prototype, 'muted', {
				...muted,
				set(this: HTMLAudioElement) { muted.set!.call(this, true); }
			});
		}
		const source = Object.getOwnPropertyDescriptor(media, 'srcObject')!;
		Object.defineProperty(media, 'srcObject', {
			...source,
			set(this: HTMLMediaElement, value: MediaProvider | null) {
				if (!testPlayback || engine === 'webkit' || !(this instanceof HTMLAudioElement)) this.muted = true;
				source.set!.call(this, value);
			}
		});

		// A page reload can request the mic before any click. Start lazily in
		// that case and retry resume on the first gesture if autoplay is blocked.
		// The oscillator only feeds a MediaStream, never the speaker destination.
		let audio: AudioContext;
		function startAudio() {
			const options = engine === 'chromium' ? { sampleRate: 48_000, sinkId: { type: 'none' } } : {};
			audio ??= new AudioContext(options);
			void audio.resume();
		}
		document.addEventListener('click', startAudio, { capture: true, once: true });

		function tone(frequency: number) {
			if (!audio) startAudio();
			const source = audio.createOscillator();
			const destination = audio.createMediaStreamDestination();
			source.frequency.value = frequency;
			source.connect(destination);
			source.start();
			return destination.stream.getAudioTracks()[0];
		}

		// Use prototype overrides as WebKit can replace the mediaDevices wrapper.
		MediaDevices.prototype.getUserMedia = async (constraints) => {
			const stream = new MediaStream();
			if (constraints?.audio) stream.addTrack(tone(440));
			if (constraints?.video) stream.addTrack(animatedVideo());
			return stream;
		};
		MediaDevices.prototype.getDisplayMedia = async options => {
			const video = animatedVideo();
			const stream = new MediaStream([video]);
			const capture = (window as Window & { displayCapture?: DisplayCapture }).displayCapture;
			if (capture) {
				capture.requests?.push(options ?? {});
				const settings = video.getSettings.bind(video);
				video.getSettings = () => ({ ...settings(), displaySurface: capture.surface });
				capture.requestedAudio = !!options?.audio;
				if (capture.withAudio && capture.requestedAudio) {
					capture.track = tone(880);
					stream.addTrack(capture.track);
				}
			}
			return stream;
		};

		function animatedVideo() {
			const canvas = document.createElement('canvas');
			canvas.width = 320;
			canvas.height = 180;
			const paint = canvas.getContext('2d')!;
			const track = canvas.captureStream(25).getVideoTracks()[0];
			let frame = 0;
			const timer = setInterval(() => {
				if (track.readyState === 'ended') return clearInterval(timer);
				paint.fillStyle = `hsl(${(frame++ * 11) % 360} 80% 50%)`;
				paint.fillRect(0, 0, canvas.width, canvas.height);
			}, 40);
			return track;
		}
	}, { engine: browser.browserType().name(), testPlayback });
	return context;
}
