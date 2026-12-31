import assert from 'node:assert/strict';
import { test } from 'node:test';
import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';

// Exercise the shipped worker without relying on service-worker installation
// on a self-signed development origin.
test('only Discard caches are retired and private resources bypass the worker', async () => {
	const origin = 'https://discard.test';
	const listeners = {};
	const removed = [];
	const reads = [];
	const writes = [];
	let active;
	const source = readFileSync(new URL('./static/sw.js', import.meta.url), 'utf8');
	runInNewContext(source, {
		URL,
		self: {
			location: { origin },
			addEventListener: (type, fn) => { listeners[type] = fn; },
			skipWaiting: () => {},
			clients: { claim: async () => {} }
		},
		caches: {
			open: async name => {
				active = name;
				return { put: async request => writes.push(request.url) };
			},
			keys: async () => ['discard-v2', 'discard-v3', active, 'discard-photos', 'other-app'],
			delete: async name => removed.push(name),
			match: async (_, options) => { reads.push(options.cacheName); }
		},
		fetch: async () => new Response('asset')
	});
	for (const type of ['install', 'activate']) {
		let done;
		listeners[type]({ waitUntil: promise => { done = promise; } });
		await done;
	}
	assert.deepEqual(removed, ['discard-v2', 'discard-v3']);
	function request(path) {
		let handled;
		listeners.fetch({
			request: new Request(new URL(path, origin)),
			respondWith: result => { handled = result; }
		});
		return handled;
	}
	for (const url of ['/api/me', '/uploads/chat.png', 'https://elsewhere.test/image.png']) {
		assert.equal(request(url), undefined);
	}
	await request('/_app/immutable/client.js');
	assert.deepEqual(reads, [active]);
	assert.deepEqual(writes, [origin + '/_app/immutable/client.js']);
});
