import adapter from '@sveltejs/adapter-static';
import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig, loadEnv } from 'vite';
import basicSsl from '@vitejs/plugin-basic-ssl';

export default defineConfig(({ mode }) => {
	const env = loadEnv(mode, '.', '');
	return {
		plugins: [
			sveltekit({
				adapter: adapter({
					pages: 'build',
					assets: 'build',
					fallback: 'index.html',
					strict: false
				})
			}),
			basicSsl()
		],
		server: {
			proxy: {
				// Only TURN needs the target host to advertise its LAN address.
				// Keep the browser Host intact for API and WebSocket origin checks.
				'/api/turn/credentials': {
					target: env.API_TARGET || 'http://localhost:4000',
					changeOrigin: true
				},
				'/api': {
					target: env.API_TARGET || 'http://localhost:4000',
					ws: true
				},
				'/uploads': {
					target: env.API_TARGET || 'http://localhost:4000',
					changeOrigin: true
				}
			}
		}
	};
});
