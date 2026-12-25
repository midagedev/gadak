<script lang="ts">
  /*
   * Page comment composer (GDK-381). The text belongs to the page's draft
   * (stores/comment-draft), so opening another document neither carries it
   * along nor drops it (GDK-2218). POST + error UX live on the write store so
   * a failure cannot skip writeRejectionMessage (GDK-637).
   */
  import { t } from '../../lib/i18n'
  import { can, isHostedDemo } from '../../lib/config'
  import { pageDraft } from '../../stores/comment-draft.svelte'
  import { pages } from '../../stores/pages.svelte'
  import { write } from '../../stores/write.svelte'
  import CommentSubmitFooter from './CommentSubmitFooter.svelte'

  let { pageKey }: { pageKey: string } = $props()

  const draft = $derived(pageDraft(pageKey))
  const busy = $derived(draft.sending !== null)
  const disabled = $derived(busy || !draft.text.trim())
  $effect(() => draft.hold())
  $effect(() => draft.save())

  async function post(key: string, text: string): Promise<boolean> {
    const res = await write.submitPageComment(key, text)
    if (res.page) pages.adoptDetail(res.page)
    return res.ok
  }

  function submit(): void {
    if (disabled) return
    const text = draft.text.trim()
    void draft.send(() => post(pageKey, text))
  }
</script>

<form
  class="mt-3 flex flex-col gap-2"
  onsubmit={(e) => {
    e.preventDefault()
    submit()
  }}
>
  <!-- GDK-1148/GDK-1152: page comments are issue comments' sibling — the
       composer asks the origin's wikiWrite axis, which is exactly the write
       path the post takes (origin.Wiki). Identity was the old, wrong proxy:
       it is empty on the built-in/paired workspaces that post fine. -->
  <textarea
    bind:value={draft.text}
    rows="2"
    placeholder={can('wikiWrite') || isHostedDemo()
      ? t('doc.commentPlaceholder')
      : t('doc.commentNeedCredentials')}
    data-testid="doc-comment-composer"
    class="w-full resize-y rounded-md border border-border-subtle bg-bg-elevated px-2.5 py-1.5 text-body text-text-primary placeholder:text-text-muted focus:border-border-strong focus:outline-none"
    onkeydown={(e) => {
      if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
        e.preventDefault()
        submit()
      }
    }}
  ></textarea>
  <CommentSubmitFooter {busy} {disabled} buttonType="submit" submitTestId="doc-comment-submit" />
</form>
