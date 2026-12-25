/*
 * A comment being written, owned by the issue or page it is for.
 *
 * The composer is a window onto one of these, never its owner: a composer
 * outlives or dies before the text in it, and an answer that comes back after
 * the reader has moved on still has to find the right box (GDK-2217,
 * GDK-2218). So the text, what belongs to it, and the send in flight live
 * here, and a send talks to its own draft whoever is on screen by then.
 *
 * localStorage holds the text under the key it has always had, and what goes
 * with the text (mentions, files, restriction) beside it. While a comment is
 * being sent it stays stored, so closing the tab mid-send loses nothing.
 */

import { untrack } from 'svelte'
import { commentDraftExtrasKey, commentDraftKey } from '../lib/storage'
import type { CommentMention, UploadedAttachment } from '../lib/types'

interface Body {
  text: string
  mentions: CommentMention[]
  attachments: UploadedAttachment[]
  visibilityKind: '' | 'role' | 'group'
  visibilityValue: string
  internal: boolean
}

/** Drafts on screen or waiting for an answer. Everything else is in storage. */
const live = new Map<string, CommentDraft>()

export class CommentDraft {
  text = $state('')
  mentions = $state.raw<CommentMention[]>([])
  attachments = $state.raw<UploadedAttachment[]>([])
  /** Restriction (GDK-528): sticky across submits while the issue is open,
   *  kept with an unsent text, never carried to another issue. */
  visibilityKind = $state<Body['visibilityKind']>('')
  visibilityValue = $state('')
  internal = $state(false)
  /** Files on their way up. */
  uploading = $state(0)
  /** Posted, not answered yet. */
  sending = $state.raw<Body | null>(null)

  #holders = 0

  /** `id` is an issue key, or `page:<page key>`. */
  constructor(readonly id: string) {
    this.#show(readStored(id))
  }

  #show(b: Body): void {
    this.text = b.text
    this.mentions = b.mentions
    this.attachments = b.attachments
    this.visibilityKind = b.visibilityKind
    this.visibilityValue = b.visibilityValue
    this.internal = b.internal
  }

  #body(): Body {
    const { text, mentions, attachments, visibilityKind, visibilityValue, internal } = this
    return { text, mentions, attachments, visibilityKind, visibilityValue, internal }
  }

  /** Keep this the one draft of its issue until the returned release runs. */
  hold(): () => void {
    this.#holders++
    live.set(this.id, this)
    return () => {
      if (--this.#holders === 0) live.delete(this.id)
    }
  }

  /** Store what is not posted yet. */
  save(): void {
    writeStored(this.id, this.sending ? before(this.sending, this.#body()) : this.#body())
  }

  /**
   * Empty the box, post, and settle on the answer: a refusal puts the text
   * back in front of anything typed meanwhile, a success drops only what was
   * sent.
   */
  async send(post: () => Promise<boolean>): Promise<boolean> {
    const release = this.hold()
    const sent = this.#body()
    this.sending = sent
    this.text = ''
    this.mentions = []
    this.attachments = []
    let ok = false
    try {
      ok = await post()
    } finally {
      this.sending = null
      if (!ok) this.#show(before(sent, this.#body()))
      this.save()
      release()
    }
    return ok
  }

  /** Upload files into this draft; they land here even if it left the screen. */
  async attach(upload: Promise<UploadedAttachment[] | null>): Promise<void> {
    const release = this.hold()
    this.uploading++
    try {
      const files = await upload
      if (files) this.attachments = [...this.attachments, ...files]
    } finally {
      this.uploading--
      this.save()
      release()
    }
  }
}

/** The draft of one issue. */
export function issueDraft(issueKey: string): CommentDraft {
  return live.get(issueKey) ?? untrack(() => new CommentDraft(issueKey))
}

/** The draft of one wiki page. */
export function pageDraft(pageKey: string): CommentDraft {
  return issueDraft(`page:${pageKey}`)
}

/** `sent` with what was typed after it. A restriction on the sent text holds
 *  for both: joining must not make a restricted text public. */
function before(sent: Body, later: Body): Body {
  const restricted = sent.visibilityKind !== '' || sent.internal ? sent : later
  const known = new Set(sent.mentions.map((m) => m.account_id))
  return {
    text: later.text.trim() ? `${sent.text}\n\n${later.text}` : sent.text,
    mentions: [...sent.mentions, ...later.mentions.filter((m) => !known.has(m.account_id))],
    attachments: [...sent.attachments, ...later.attachments],
    visibilityKind: restricted.visibilityKind,
    visibilityValue: restricted.visibilityValue,
    internal: restricted.internal,
  }
}

function readStored(id: string): Body {
  const body: Body = {
    text: '',
    mentions: [],
    attachments: [],
    visibilityKind: '',
    visibilityValue: '',
    internal: false,
  }
  try {
    body.text = localStorage.getItem(commentDraftKey(id)) ?? ''
    const extras = localStorage.getItem(commentDraftExtrasKey(id))
    if (extras) Object.assign(body, JSON.parse(extras))
  } catch {
    /* private mode, or extras this build cannot read — the text is what counts */
  }
  return body
}

function writeStored(id: string, { text, ...extras }: Body): void {
  const rich =
    extras.mentions.length > 0 ||
    extras.attachments.length > 0 ||
    extras.visibilityKind !== '' ||
    extras.internal
  try {
    if (text.trim()) localStorage.setItem(commentDraftKey(id), text)
    else localStorage.removeItem(commentDraftKey(id))
    if (text.trim() && rich) localStorage.setItem(commentDraftExtrasKey(id), JSON.stringify(extras))
    else localStorage.removeItem(commentDraftExtrasKey(id))
  } catch {
    /* private mode / quota — draft is best-effort */
  }
}
