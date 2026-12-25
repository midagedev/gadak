<script lang="ts">
  import { untrack } from 'svelte'
  import { fly } from 'svelte/transition'
  import { initLocale } from './lib/i18n'
  import { t } from './lib/i18n'
  import { browserHistory, systemBack } from './lib/back'
  import { app, boot, closeTop, hasBackTarget, openIssue, openPage, startClock } from './lib/store.svelte'
  import { bindKeyboardBand } from '../../web/src/lib/keyboard'
  import Unreachable from './screens/Unreachable.svelte'
  import Issues from './screens/Issues.svelte'
  import Settings from './screens/Settings.svelte'
  import Shell from './screens/Shell.svelte'
  import Sprints from './screens/Sprints.svelte'
  import Retro from './screens/Retro.svelte'
  import Detail from './screens/Detail.svelte'
  import PageDetail from './screens/PageDetail.svelte'
  import ToastHost from './ui/ToastHost.svelte'

  /*
   * The detail the layer is painting, which outlives `app.detail` by the
   * length of the fly-out (GDK-1997).
   *
   * A prop in Svelte 5 is a getter, so `issueKey={app.detail.key}` is not
   * read once at render — it is read whenever the child reads `issueKey`.
   * The layer keeps its DOM for the 200ms outro after the detail closes,
   * and `screens/Detail.svelte` re-reads the prop in the continuation of
   * its own fetch (`if (key === issueKey)`, the guard that drops a response
   * for an issue the screen has moved off). Close the detail while that
   * request is still in flight and the continuation reads `.key` on null:
   * `Cannot read properties of null (reading 'key')`, an uncaught error on
   * the page. It is a race, so it surfaced as one CI failure in twenty-five
   * green runs on an unchanged tree, and reproduces every time with the
   * detail response delayed 700ms.
   *
   * Guarding the continuations is the wrong layer — there are a dozen of
   * them across two screens and the next one added would not know. This is
   * the one place the child's view of "which issue" is decided, so it is
   * the place that has to keep answering after the store has moved on: the
   * last non-null detail, held here, handed down as a plain value.
   */
  let lastDetail: { kind: 'issue' | 'page'; key: string } | null = null
  function shownDetail(): { kind: 'issue' | 'page'; key: string } {
    if (app.detail) lastDetail = { kind: app.detail.kind, key: app.detail.key }
    // Non-null by construction: every caller is inside `{#if app.detail}`,
    // so the first evaluation always happens with a detail open.
    return lastDetail as { kind: 'issue' | 'page'; key: string }
  }

  // Vocabulary has one owner (DESIGN.md §3.6): pick the locale once, before
  // the first render, so every t() below reads the same catalog table.
  initLocale()

  // Navigation shell (DESIGN.md §2, GDK-902): one column, one owner. The
  // list is always mounted (its scroll survives every excursion); the Shell
  // mounts on the latch that says it has been the owner at least once, so the
  // phone does not boot a PTY it was never
  // asked for — and stays mounted afterwards, hidden, so the session
  // survives a switch back. Two push layers above them, never both: the
  // Settings screen and the Detail.
  $effect(() => {
    // Untracked: boot() reads store state it also writes, and ran two or three
    // times per launch. A second run is a new session, which drops the issue
    // a cold link opened.
    untrack(() => void boot())
    return startClock()
  })

  // One owner for system back (DESIGN.md §2). Sheets register themselves;
  // this bind is the only history listener in the app. Since GDK-1970 the
  // seam is browserHistory() — window.history plus the hash read it cannot
  // make — and the bind also knows how to read the open detail and how to
  // reopen one, so the detail can be a real history entry on the hosted
  // page instead of store-only state a browser swipe walks past.
  $effect(() => {
    // The order is the entry/exit table's: detail, then a push layer, then
    // the palette. Both live in the store so the order is one statement and
    // a unit can read it (GDK-902).
    return systemBack.bind(
      browserHistory(),
      window,
      hasBackTarget,
      closeTop,
      () => app.detail,
      (kind, key) => (kind === 'issue' ? openIssue(key) : openPage(key)),
    )
  })

  // The keyboard band's one owner (GDK-1971): #app is the mount frame
  // (index.html's <div id="app">, the fixed layout viewport of DESIGN.md
  // §4.2), and this is the only place the band is written. Everything the
  // software keyboard covers reads it back as the --keyboard-inset CSS
  // variable — the scroll containers pad themselves out of the band, the
  // sheet panels lose it from their max-height — while the composers that
  // must ride ABOVE the keys keep the keyboardInset action (web/src/lib/keyboard.ts
  // owns both, one formula).
  $effect(() => {
    return bindKeyboardBand(document.getElementById('app')!)
  })

  // The detail ↔ history frame sync (GDK-1970): the store stays the owner
  // of what is open; this effect is the only thing that translates a store
  // change into a history change. Declared after the bind effect so the
  // seam exists before the first sync runs.
  $effect(() => {
    systemBack.syncDetail(app.detail)
  })

  const reduceMotion =
    typeof matchMedia !== 'undefined' && matchMedia('(prefers-reduced-motion: reduce)').matches
</script>

{#if app.phase === 'boot'}
  <!-- Sub-100ms blank in app colors; the first real screen paints from cache. -->
  <div class="boot"></div>
{:else if app.phase === 'unreachable'}
  <Unreachable />
{:else}
  <div class="column">
    <div class="pane" class:off={app.owner !== 'list'}><Issues /></div>
    {#if app.shellEntered}
      <div class="pane" class:off={app.owner !== 'shell'}><Shell /></div>
    {/if}
    <!-- The sprint list (GDK-1827), on the shell's own latch pattern: mounted
         only once the palette has sent the column there, hidden with `.off`
         afterwards — a workspace without sprints never pays for this pane. -->
    {#if app.sprintsEntered}
      <div class="pane" class:off={app.owner !== 'sprints'}><Sprints /></div>
    {/if}
    <!-- The retro (GDK-1827, second half) on the same latch pattern, with one
         difference the comment above states for sprints too: the screen pays
         its own fetch on entry, so an unentered phone pays nothing and a
         workspace whose serve cannot answer the route pays it only on the
         tap that asked. -->
    {#if app.retroEntered}
      <div class="pane" class:off={app.owner !== 'retro'}><Retro /></div>
    {/if}
  </div>
  {#if app.layer === 'settings'}
    <!-- Same layer class and z-order as the detail, and never both: the
         store refuses to open this one over a Detail, and a Detail cannot
         be opened from here. -->
    <div
      class="detail-layer settings-layer"
      transition:fly={{ x: reduceMotion ? 0 : 80, duration: reduceMotion ? 0 : 200, opacity: 0.4 }}
    >
      <Settings />
    </div>
  {/if}
  {#if app.detail}
    {@const d = shownDetail()}
    <div
      class="detail-layer"
      transition:fly={{ x: reduceMotion ? 0 : 80, duration: reduceMotion ? 0 : 200, opacity: 0.4 }}
    >
      {#key `${d.kind}:${d.key}`}
        {#if d.kind === 'issue'}
          <Detail issueKey={d.key} />
        {:else}
          <PageDetail pageKey={d.key} />
        {/if}
      {/key}
    </div>
  {/if}
  <!-- The app-level announcer (GDK-1504): one host for every transient
       verdict, above the detail layer so a copy from a description or a
       page body is visible wherever it happened. Empty in itself. -->
  <ToastHost />
{/if}

<style>
  .boot {
    flex: 1 1 auto;
    background: var(--color-bg-base);
  }
  .column {
    position: relative;
    flex: 1 1 auto;
    min-height: 0;
    display: flex;
  }
  .pane {
    flex: 1 1 auto;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .pane.off {
    display: none;
  }
  .detail-layer {
    position: absolute;
    inset: 0;
    z-index: 20;
    display: flex;
    flex-direction: column;
  }
</style>
