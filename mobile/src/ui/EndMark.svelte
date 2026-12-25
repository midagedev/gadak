<script lang="ts">
  // The end of the drawn rows. A new one after every step (the key), so that
  // one still in view asks again.
  import { nearEnd } from '../../../web/src/lib/draw-more'

  let { rows, total }: { rows: { shown: number; more(): void }; total: number } = $props()
</script>

{#if rows.shown < total}
  {#key rows.shown}<div use:nearEnd={rows.more} aria-hidden="true"></div>{/key}
{/if}
