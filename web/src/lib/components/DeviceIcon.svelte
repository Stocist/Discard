<script lang="ts">
	import type { DeviceKind } from '#lib/sessions.ts';
	let { kind }: { kind: DeviceKind } = $props();
	const label = $derived(kind === 'phone' ? 'Phone' : kind === 'tablet' ? 'Tablet' : 'Desktop');
</script>

<svg aria-label={label} role="img" viewBox="0 0 24 24" width="17" height="17"
	fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round">
	<title>{label}</title>
	{#if kind === 'phone'}
		<rect x="6" y="2" width="12" height="20" rx="2.8" />
		<path d="M11 18.5h2" />
	{:else if kind === 'tablet'}
		<rect x="3.5" y="2" width="17" height="20" rx="2.7" />
		<path d="M10 18.5h4" />
	{:else}
		<rect x="2" y="3.5" width="20" height="13.5" rx="2" />
		<path d="M12 17v4M8 21h8" />
	{/if}
</svg>
