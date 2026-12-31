import { readdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

// Go resolves overlay paths relative to the repo root where go build runs.
// Embed this build without overwriting the checked-in development placeholder.
const replace = {};
for (const file of readdirSync('build', { recursive: true, withFileTypes: true })) {
	if (!file.isFile()) continue;
	const path = join(file.parentPath, file.name);
	replace[join('internal/frontend', path)] = join('web', path);
}
writeFileSync('.svelte-kit/go-overlay.json', JSON.stringify({ Replace: replace }));
