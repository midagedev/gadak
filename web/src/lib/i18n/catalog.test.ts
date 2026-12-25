import { readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, test } from 'vitest'
import { en, ja, ko, messages, type MessageKey } from './catalog'
import { WRITE_ERROR_KEYS } from './errors'
import { detail } from './messages/detail'
import { common } from './messages/common'
import { fields } from './messages/fields'
import { list } from './messages/list'
import { personal } from './messages/personal'
import { settings } from './messages/settings'
import { shell } from './messages/shell'
import { write } from './messages/write'

const HERE = dirname(fileURLToPath(import.meta.url))
const WRITE_CREATE_GO = join(HERE, '../../../../internal/server/write_create.go')
const WEB_SRC = join(HERE, '../..')
const E2E_ROOT = join(HERE, '../../../../e2e')
// The phone is a second app with its own tsconfig and its own lockfile, and
// it reads this catalog. Nothing at the repo root typechecks it, so a key
// deleted here stays green through every web gate and turns the Mobile CI
// job red on its own (2026-08-26, `terminal.unavailable`).
const MOBILE_SRC = join(HERE, '../../../../mobile/src')

/**
 * Keys built at runtime, not written as literals:
 *   fieldLabel        → `field.${field}`     (index.ts)
 *   columnLabel       → `column.${key}`      (index.ts)
 *   categoryLabel     → `category.${cat}`    (index.ts)
 *   deployStateLabel  → `deploy.${state}`    (index.ts)
 *
 * A prefix allowlist, not a key allowlist: `category.done` stays legal without
 * a quoted mention, and a brand-new unused key under the same prefix will not
 * fail. That is the honest limit — do not grow this into a list of keys.
 */
const DYNAMIC_KEY_PREFIXES = ['category.', 'field.', 'column.', 'deploy.'] as const

function hasDynamicPrefix(key: string): boolean {
  return DYNAMIC_KEY_PREFIXES.some((p) => key.startsWith(p))
}

function walkSourceFiles(dir: string, acc: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    if (name === 'node_modules' || name === 'dist') continue
    const p = join(dir, name)
    if (statSync(p).isDirectory()) {
      walkSourceFiles(p, acc)
      continue
    }
    if (name.endsWith('.ts') || name.endsWith('.svelte') || name.endsWith('.js')) acc.push(p)
  }
  return acc
}

/**
 * Catalog keys with no quoted mention in the scanned tree.
 *
 * Reads: every `.ts` / `.svelte` / `.js` under `web/src` and `e2e`.
 * Skips: `messages/*.ts` (definitions) and the derived `en.ts` / `ko.ts` /
 *   `ja.ts` re-exports. Keys live once under messages/, not in three
 *   locale files.
 * Extra references: `WRITE_ERROR_KEYS` values (looked up at runtime, defined
 *   in `errors.ts`).
 * Misses: Go, docs, tools, desktop, contrib, `web/index.html`, `web/public/`,
 *   concatenated keys (`'common' + '.yes'`), unquoted mentions.
 */
function isCatalogDefinition(p: string): boolean {
  const n = p.replaceAll('\\', '/')
  if (n.includes('/i18n/messages/')) return true
  return /\/i18n\/(en|ko|ja)\.ts$/.test(n)
}

function unusedCatalogKeys(): string[] {
  const files = [
    ...walkSourceFiles(WEB_SRC),
    ...walkSourceFiles(E2E_ROOT),
    ...walkSourceFiles(MOBILE_SRC),
  ].filter((f) => !isCatalogDefinition(f))
  const blobs = files.map((f) => readFileSync(f, 'utf8'))
  const extra = new Set<string>(Object.values(WRITE_ERROR_KEYS))
  const unused: string[] = []
  for (const key of Object.keys(en)) {
    if (hasDynamicPrefix(key)) continue
    if (extra.has(key)) continue
    const needles = [`'${key}'`, `"${key}"`, '`' + key + '`']
    if (blobs.some((s) => needles.some((n) => s.includes(n)))) continue
    unused.push(key)
  }
  return unused
}

/**
 * Prefixes the phone owns outright: keys here may be phone-only by design
 * (56 `app.*`, 13 `terminal.strip.*`, 4 `terminal.refusal.*` at the 2026-09-15
 * census; 6 `terminal.refusal.*` after GDK-1972 added the viewer and hosted
 * sentences) and are exempt from the web/src-citation requirement.
 */
const PHONE_OWNED_PREFIXES = ['app.', 'terminal.'] as const

function isPhoneOwned(key: string): boolean {
  return PHONE_OWNED_PREFIXES.some((p) => key.startsWith(p))
}

/**
 * The set of catalog keys a web/src grep can see — the same tree, the same
 * needles and the same exemptions as `unusedCatalogKeys`, minus mobile/src
 * and e2e. This is what a web round reads before calling a key dead, so test
 * files count: a key cited only by a web test is still protected (deleting
 * it turns that test red), which is the failure mode this gate closes.
 * `includeTests: false` is the UI-only view the dead-entries check needs —
 * this file's own exception list lives under web/src, and counting it would
 * launder every entry into "cited".
 */
function webCitedKeys(includeTests = true): Set<string> {
  const files = walkSourceFiles(WEB_SRC).filter(
    (f) => !isCatalogDefinition(f) && (includeTests || !f.endsWith('.test.ts')),
  )
  const blobs = files.map((f) => readFileSync(f, 'utf8'))
  const extra = new Set<string>(Object.values(WRITE_ERROR_KEYS))
  const cited = new Set<string>()
  for (const key of Object.keys(en)) {
    if (hasDynamicPrefix(key)) continue
    if (extra.has(key)) {
      cited.add(key)
      continue
    }
    const needles = [`'${key}'`, `"${key}"`, '`' + key + '`']
    if (blobs.some((s) => needles.some((n) => s.includes(n)))) cited.add(key)
  }
  return cited
}

/**
 * Keys that stay phone-only in a shared namespace on purpose. Same contract
 * as ALLOWED_BYTE_EQUAL below: an entry states its reason, and an entry
 * whose key gains a web/src citation (or dies) is stale and fails the
 * dead-entries check.
 *
 * The 2026-09-15 census (GDK-1923) counted 26 such keys. One was renamed
 * under the phone prefix this round (`list.searchIdleHint` →
 * `app.searchIdleHint`). The 25 below are all live on the phone — every one
 * is a real t() call in shipped mobile source, none is dead — and their
 * rename needs either a catalog file outside messages/list.ts or a mobile
 * screen outside the file boundary of the round that wrote this gate
 * (Detail.svelte was under concurrent edit). Each line says where the phone
 * reads it; moving a key to `app.*` is a mobile round's call, and removing
 * its entry here is how that round closes it.
 *
 * The 2026-09-16 phone write-feedback round (GDK-1964/1965/1945) added five
 * under the same contract — three write-flow words the desk's write flow has
 * its own keys for, two Settings terminal-offer refusals — 25 → 30. The
 * declared-name round (GDK-1973) added the hosted sentence that replaces
 * hostedNoViewer once a name is set — 30 → 31.
 */
const ALLOWED_PHONE_ONLY = new Map<string, string>([
  // ── phone affordances wearing a shared prefix; eventual home app.* ──
  ['sprints.title', 'sprints screen title + palette row (phone); the desk has a board'],
  ['sprints.none', 'sprints screen empty state (phone); the desk has a board'],
  ['sprints.state.active', 'sprint state badge (phone Sprints screen); the desk has a board'],
  ['sprints.state.closed', 'sprint state badge (phone Sprints screen); the desk has a board'],
  ['sprints.state.future', 'sprint state badge (phone Sprints screen); the desk has a board'],
  ['retro.tableDesktop', 'phone retro screen’s pointer to the desk’s week table (Retro, GDK-1827); the desk’s retro IS the table'],
  ['common.applying', 'inline transition feedback (Detail meta line); the desk applies transitions with no inline state'],
  ['list.nothingOpenAssigned', 'assigned-scope empty state (Issues); the desk list renders its own empty states'],
  ['list.noIdentityFilter', 'no-identity-on-serve note (Issues), pair of the row above'],
  ['sidebar.scopeOpenDesktop', 'blocked-scope rows say to open the desktop (AttachmentGrid, DeskRow) — the phone cannot render those scopes by design'],
  ['sidebar.scopeShowAll', 'palette show-all-{n} row (Palette); named for the sidebar scopes it ranks'],
  ['pairing.noIdentityLocal', 'local-serve pairing note (Settings); the desk pairing UI says it differently'],
  ['settings.termOfferWrongScope', 'terminal-offer scope refusal (Settings); the desk pairing UI says it differently (GDK-1945)'],
  ['settings.termOfferExpired', 'terminal-offer expired refusal (Settings); pair of the row above'],
  // ── hosted mode (GDK-1966): the phone served by gadak serve at /m/ over the
  //    tailnet; the desk is never hosted, so these four have no desk reader ──
  ['settings.hostedTitle', 'hosted-connection section title (Settings, GDK-1966)'],
  ['settings.hostedViewer', 'viewer identity from tailscale serve headers (Settings, GDK-1966)'],
  ['settings.hostedNoViewer', 'no-identity degradation sentence when reached without tailscale serve (Settings, GDK-1966)'],
  ['settings.hostedDeclared', 'declared-name sentence that replaces the row above once a name is set (Settings, GDK-1973)'],
  ['settings.hostedUnreachable', 'page not served by gadak serve (PairGate, GDK-1966)'],
  ['settings.hostedAddHome', 'home-screen install hint (Settings, GDK-1970)'],
  // ── the desk's half of the description conflict lands in its own round ──
  ['write.descriptionChanged', 'description conflict (DescriptionSheet, GDK-2201)'],
  ['write.descriptionShowCurrent', 'description conflict (DescriptionSheet, GDK-2201)'],
  ['write.descriptionTakeCurrent', 'description conflict (DescriptionSheet, GDK-2201)'],
  ['write.descriptionSaveMine', 'description conflict (DescriptionSheet, GDK-2201)'],
  // ── phone detail screen: the desk panel renders these facts under its own
  //    section keys (description/comments/…) or not at all (no Fields
  //    section, no share verb, tap-to-play media) ──
  ['detail.fields', 'Fields section heading (Detail); the desk panel has no Fields section'],
  ['detail.noComments', 'empty-comments line (Detail, PageDetail); the desk shows its own empty hint'],
  ['detail.resume.dismiss', 'resume-banner dismiss verb (Detail)'],
  ['detail.share', 'share button (Detail); the desk has no share verb'],
  ['detail.attachmentTapToPlay', 'tap-to-play media hint (AdfBody); the desk autoplays on click'],
  ['detail.attachmentLoading', 'inline media loading state (AdfBody)'],
  ['detail.attachmentLoadFailed', 'inline media failure/retry state (AdfBody)'],
  ['detail.attachmentCopiesLink', 'attachment chip tooltip (AdfBody)'],
  ['detail.viewerClose', 'fullscreen viewer close verb (AttachmentViewer)'],
  ['detail.updatedWhen', 'updated-{when} meta line (Detail)'],
  ['detail.byline', 'by-{name} meta line (Detail)'],
  // ── phone write flow: the desk write flow uses its own keys (toasts,
  //    comment composer) and has no child-creation sheet, ADF force-ask or
  //    move-status sheet ──
  ['write.newChild', 'new-child sheet title/verb (CreateSheet, Detail)'],
  ['write.descriptionForceAsk', 'ADF force-ask line (Detail description editor)'],
  ['write.descriptionReplace', 'force-ask confirm verb (Detail)'],
  ['write.draftRestored', 'draft-restored note (CreateSheet, Detail, PageDetail)'],
  ['write.moveStatus', 'move-status sheet title (Detail)'],
  ['write.askingServer', 'asking-server placeholder (move-status sheet)'],
  ['write.noTransitionsFrom', 'no-transitions empty line (move-status sheet)'],
  ['write.transitionNeedsFields', 'needs-fields suffix (move-status sheet)'],
  ['write.currentStatus', 'current-status line atop the move-status sheet (TransitionSheet, GDK-1965)'],
  ['write.statusMoved', 'status-move success toast (Detail, GDK-1964)'],
  ['write.fieldSaved', 'field-save success toast naming its field (Detail, GDK-1964)'],
])


function failCreateCodes(src: string): string[] {
  const start = src.indexOf('func failCreate(')
  expect(start, 'internal/server/write_create.go must define failCreate').toBeGreaterThanOrEqual(0)
  const rest = src.slice(start)
  const next = rest.indexOf('\nfunc ', 1)
  const body = next === -1 ? rest : rest.slice(0, next)
  const codes = [...body.matchAll(/fail\(\s*w\s*,\s*[^,]+,\s*"([a-z][a-z0-9_]*)"\s*\)/g)].map(
    (m) => m[1],
  )
  expect(codes.length, 'failCreate must emit at least one fail() wire code').toBeGreaterThan(0)
  return [...new Set(codes)]
}

/**
 * `t('some.key')` literals in a tree, as (key, file) pairs.
 *
 * Deliberately literal-only: a key built at runtime is invisible here, which
 * is the same honest limit `unusedCatalogKeys` carries.
 */
function quotedTKeys(root: string): { key: string; file: string }[] {
  const out: { key: string; file: string }[] = []
  for (const file of walkSourceFiles(root)) {
    const src = readFileSync(file, 'utf8')
    for (const m of src.matchAll(/\bt\(\s*'([A-Za-z][\w-]*(?:\.[\w-]+)+)'/g)) {
      out.push({ key: m[1], file })
    }
  }
  return out
}

describe('catalog contracts', () => {
  // The web suite runs on every change; mobile's does not. So the web suite
  // is where a key the phone depends on has to be defended — otherwise the
  // first sign of a deletion is a red CI job on a diff that never opened
  // mobile/.
  test('every key the phone asks for exists in the catalog', () => {
    const refs = quotedTKeys(MOBILE_SRC)
    expect(refs.length, 'mobile/src must contain t() calls at all').toBeGreaterThan(10)
    const missing = refs
      .filter(({ key }) => !hasDynamicPrefix(key) && !(key in en))
      .map(({ key, file }) => `${key} (${file.slice(file.indexOf('mobile/'))})`)
    expect([...new Set(missing)], missing.join('\n')).toEqual([])
  })


  test('derived locale tables match the per-key catalog', () => {
    // t() reads the derived tables; a mismatch here is copy that the UI
    // never shows.
    const failures: string[] = []
    for (const key of Object.keys(messages) as MessageKey[]) {
      if (en[key] !== messages[key].en) failures.push(`en.${key}`)
      if (ko[key] !== messages[key].ko) failures.push(`ko.${key}`)
      if (ja[key] !== messages[key].ja) failures.push(`ja.${key}`)
    }
    expect(failures, failures.join('\n')).toEqual([])
  })

  test('domain catalogs do not share keys', () => {
    const parts: Record<string, object> = {
      common,
      fields,
      list,
      shell,
      personal,
      detail,
      write,
      settings,
    }
    const seen = new Map<string, string>()
    const dups: string[] = []
    for (const [name, part] of Object.entries(parts)) {
      for (const key of Object.keys(part)) {
        const prev = seen.get(key)
        if (prev) dups.push(`${key} in ${prev} and ${name}`)
        else seen.set(key, name)
      }
    }
    expect(dups, dups.join('\n')).toEqual([])
    expect(seen.size, `keys=${seen.size} locales=3`).toBe(Object.keys(en).length)
  })

  test('empty-project label says every project (en/ko catalogs)', () => {
    expect(en['settings.sourcesNoProjects']).toMatch(/every project/)
    expect(ko['settings.sourcesNoProjects']).toContain('모든 프로젝트')
  })

  test('every failCreate wire code maps to a catalog sentence', () => {
    const src = readFileSync(WRITE_CREATE_GO, 'utf8')
    const codes = failCreateCodes(src)
    const missing = codes.filter((c) => !(c in WRITE_ERROR_KEYS))
    expect(missing, `unmapped failCreate codes: ${missing.join(', ')}`).toEqual([])
    for (const code of codes) {
      const key = WRITE_ERROR_KEYS[code as keyof typeof WRITE_ERROR_KEYS]
      expect(en[key].length, `en ${key}`).toBeGreaterThan(0)
      expect(ko[key].length, `ko ${key}`).toBeGreaterThan(0)
      expect(ja[key].length, `ja ${key}`).toBeGreaterThan(0)
    }
  })

  test('no catalog value is empty or whitespace-only', () => {
    // GDK-620: the same-key test this replaces re-proved at runtime what
    // the type clause already enforces. That clause is now `satisfies
    // Record<string, Message>` on each messages/*.ts object (a missing
    // locale is a type error). The type clause still cannot see '' — a
    // blank value ships missing UI copy in exactly one locale. That axis
    // stays here.
    const failures: string[] = []
    for (const [locale, table] of [
      ['en', en],
      ['ko', ko],
      ['ja', ja],
    ] as const) {
      for (const [key, value] of Object.entries(table)) {
        if (value.trim() === '') failures.push(`${locale}.${key}=${JSON.stringify(value)}`)
      }
    }
    expect(failures, failures.join('\n')).toEqual([])
  })

  test('ko and ja preserve every en placeholder token', () => {
    // Types force the key set; they cannot see `{n}` vs `{count}` inside a
    // string. Compare the multiset of `{…}` tokens (counts, not just
    // presence) so a translation cannot drop, rename, invent, or repeat a
    // placeholder the runtime substitutes — '{n}건 ({n})' against en's
    // '{n} issues' substitutes the same value twice and is a copy/paste
    // defect, not a translation.
    const tokenRe = /\{[^{}]+\}/g
    const tokens = (s: string): string[] => [...(s.match(tokenRe) ?? [])].sort()
    const failures: string[] = []
    for (const key of Object.keys(en) as (keyof typeof en)[]) {
      // A dual-form en value (GDK-1947) carries each placeholder once per
      // segment; ko/ja, having no plural rule, carry it once for the whole
      // value. Each segment is compared separately, so a plural form cannot
      // drop, rename, invent, or repeat a placeholder any more than a whole
      // value could.
      for (const segment of en[key].split('|')) {
        const want = tokens(segment)
        for (const [locale, table] of [
          ['ko', ko],
          ['ja', ja],
        ] as const) {
          const got = tokens(table[key])
          if (got.join('\0') !== want.join('\0')) {
            failures.push(
              `${locale}.${key}: en=${JSON.stringify(want)} ${locale}=${JSON.stringify(got)}`,
            )
          }
        }
      }
    }
    expect(failures, failures.join('\n')).toEqual([])
  })

  test('every catalog key is referenced or sits under a dynamic prefix', () => {
    // The scan reads every source file under web/src, e2e and mobile/src —
    // thousands of reads that fit the default timeout standalone but not
    // under the full suite's parallel workers (measured 5.8s, limit 5s). The
    // assertion is unchanged; only the budget reflects the walk it pays for.
    const unused = unusedCatalogKeys()
    expect(unused, unused.join('\n')).toEqual([])
  }, 30_000)

  test('a shared-namespace key is cited under web/src, not phone-only (GDK-1923)', () => {
    // The unused-key scan above reads web/src, e2e and mobile/src as one
    // merged tree, so a key only the phone cites counts as referenced. A
    // web round greps web/src before calling a key dead — on 2026-08-26 that
    // deleted `terminal.unavailable`, every web gate stayed green, and only
    // the Mobile CI job went red. The phone owns two prefixes outright
    // (`app.*`, `terminal.*`); anywhere else a key with no web/src citation
    // is a twin waiting for that deletion, and fails here until it is
    // renamed under a phone prefix or its exception below states why it
    // stays. field./column./category./deploy. keys are web-owned by
    // construction (fieldLabel() and siblings build them at runtime) and
    // sit outside this check for the same reason as the scan above.
    const web = webCitedKeys()
    const strays = Object.keys(en).filter(
      (k) =>
        !isPhoneOwned(k) &&
        !hasDynamicPrefix(k) &&
        !web.has(k) &&
        !ALLOWED_PHONE_ONLY.has(k),
    )
    expect(strays, strays.join('\n')).toEqual([])
  }, 30_000)

  test('every phone-only exception still names a phone-only key — no dead entries', () => {
    // Same contract as the ALLOWED_BYTE_EQUAL list below: once a key gains a
    // web/src citation, is renamed under a phone prefix, or dies, its entry
    // must go — otherwise "phone-only allowed" quietly grows to cover
    // whatever lands next. The citation view here is UI-only: a test's
    // citation protects a key without making it less phone-only.
    const web = webCitedKeys(false)
    const stale: string[] = []
    for (const key of ALLOWED_PHONE_ONLY.keys()) {
      if (isPhoneOwned(key) || hasDynamicPrefix(key)) {
        stale.push(`${key}: phone-owned or dynamic prefix — remove the entry`)
        continue
      }
      if (!(key in en)) {
        stale.push(`${key}: key no longer exists`)
        continue
      }
      if (web.has(key)) stale.push(`${key}: web/src cites it now — remove the entry`)
    }
    expect(stale, stale.join('\n')).toEqual([])
  }, 30_000)

  test('each status category has exactly one catalog key', () => {
    // category.inProgressSpaced was a second in-progress string. The owner is
    // categoryLabel(); one key per category is the containment.
    for (const cat of ['new', 'inprogress', 'done'] as const) {
      const keys = Object.keys(en).filter((k) => {
        if (!k.startsWith('category.')) return false
        const suffix = k.slice('category.'.length).toLowerCase()
        return suffix === cat || suffix.startsWith(cat)
      })
      expect(keys, `aliases of category.${cat}`).toEqual([`category.${cat}`])
    }
  })

  test('sync-status strings live in the sync.* family only (GDK-136)', () => {
    // sidebar.sync* and freshness.* were second and third copies of the
    // sync-status vocabulary under other domains' prefixes — byte-identical
    // strings that had already scarred once (sidebar.syncFailed vs
    // sync.settledFailed disagreeing in shape when one was reworded). One
    // family is the containment: a sync-state sentence goes under sync.*,
    // not into a component-local prefix. The render-side tripwire is
    // e2e/freshness.spec.ts's exact-string assertions — the move must keep
    // them green, which is why this gate keys on names, not values.
    const strays = Object.keys(en).filter(
      (k) => k.startsWith('freshness.') || k.startsWith('sidebar.sync'),
    )
    expect(strays, strays.map((k) => `${k} = ${en[k as MessageKey]}`).join('\n')).toEqual([])
  })

  test('Korean catalog has no competing spelling of settled terms', () => {
    // Found by eye (v0.16 audit F5): 진행중 next to 진행 중, and {n} 이슈 next
    // to {n}건, on one Korean screen. Canonicals:
    //   진행 중  — Jira KO, AGENTS.md transition example, English "In progress"
    //   {n}건    — already the list / body-match / epic / sync counter
    // Exclusions (not competing spellings of those terms):
    //   qa.inProgress "진행"        — QA run-state glyph, not the category
    //   group.byStatusCategory      — "진행 단계", no 진행중 substring
    //   settings.runtimeIssues      — "이슈 {n}건": noun-led counter, not {n} 이슈
    //   bare 이슈                    — section/noun copy (새 이슈, 이슈가 없습니다)
    const failures: string[] = []
    for (const [key, value] of Object.entries(ko)) {
      if (value.includes('진행중')) {
        failures.push(`${key}=${JSON.stringify(value)} contains "진행중" (use "진행 중")`)
      }
      if (/\{n\}\s*이슈/.test(value)) {
        failures.push(`${key}=${JSON.stringify(value)} uses "{n} 이슈" (use "{n}건")`)
      }
    }
    expect(failures, failures.join('\n')).toEqual([])
  })

  test('list and sidebar issue counts use the same Korean unit', () => {
    const unitOf = (s: string): 'geon' | 'issue' | 'other' => {
      if (/\{n\}\s*건/.test(s)) return 'geon'
      if (/\{n\}\s*이슈/.test(s)) return 'issue'
      return 'other'
    }
    const list = ko['list.countIssues']
    const side = ko['sidebar.issueCount']
    const listUnit = unitOf(list)
    const sideUnit = unitOf(side)
    expect(
      listUnit,
      `list.countIssues=${JSON.stringify(list)} must use 건 or 이슈`,
    ).not.toBe('other')
    expect(
      sideUnit,
      `sidebar.issueCount=${JSON.stringify(side)} must match list.countIssues=${JSON.stringify(list)} (${listUnit})`,
    ).toBe(listUnit)
  })

  test('Japanese catalog has no competing spelling of settled terms', () => {
    // Canonicals (Japanese Jira Cloud):
    //   課題     — not イシュー
    //   進行中   — status category; not 進行 中
    //   {n}件    — issue/document counter (ko {n}건)
    // Exclusions:
    //   qa.inProgress "進行"           — QA run-state glyph, not the category
    //   settings.runtimeIssues         — "課題 {n}件": noun-led counter, not {n}件 alone
    //                                    (so the sidebar pool "{n}件" stays unique on screen)
    const failures: string[] = []
    for (const [key, value] of Object.entries(ja)) {
      if (value.includes('イシュー')) {
        failures.push(`${key}=${JSON.stringify(value)} contains "イシュー" (use "課題")`)
      }
      if (value.includes('進行 中')) {
        failures.push(`${key}=${JSON.stringify(value)} contains "進行 中" (use "進行中")`)
      }
      if (/\{n\}\s*課題/.test(value)) {
        failures.push(`${key}=${JSON.stringify(value)} uses "{n} 課題" (use "{n}件")`)
      }
    }
    expect(failures, failures.join('\n')).toEqual([])
  })

  test('list and sidebar issue counts use the same Japanese unit', () => {
    const unitOf = (s: string): 'ken' | 'kadai' | 'other' => {
      if (/\{n\}\s*件/.test(s)) return 'ken'
      if (/\{n\}\s*課題/.test(s)) return 'kadai'
      return 'other'
    }
    const list = ja['list.countIssues']
    const side = ja['sidebar.issueCount']
    const listUnit = unitOf(list)
    const sideUnit = unitOf(side)
    expect(
      listUnit,
      `list.countIssues=${JSON.stringify(list)} must use 件 or 課題`,
    ).not.toBe('other')
    expect(
      sideUnit,
      `sidebar.issueCount=${JSON.stringify(side)} must match list.countIssues=${JSON.stringify(list)} (${listUnit})`,
    ).toBe(listUnit)
  })
})

/**
 * Wiki-object catalog keys (mirrored Confluence pages / documents).
 * browse.* is a different object (browser tabs) and is excluded on purpose.
 */
function isWikiObjectKey(key: string): boolean {
  return /^(doc\.|docs\.|sidebar\.docs|list\.doc|person\.docs|palette\.sectionDocs|palette\.actionDocs|palette\.docCount|history\.tabDocs|history\.emptyHint|settings\.confluence|settings\.sourcesNoSpaces|settings\.sourcesSpaces|settings\.roleBody|sync\.busyDocuments|sync\.partial|shortcuts\.sectionColumnViews|shortcuts\.tabMoveRows|shortcuts\.closeColumnView|onboarding\.builtIn)/.test(
    key,
  )
}

describe('GDK-652 wiki-object noun: one noun per locale', () => {
  // Counted 2026-08-23 against wiki-object keys (browse.* excluded):
  //   EN document(s) 35 keys vs page(s) 12 → document
  //   KO 문서 44 vs 페이지 4 → 문서
  //   JA ドキュメント 37 vs ページ 12 → ドキュメント
  test('wiki-object strings do not use the competing page noun', () => {
    const failures: string[] = []
    for (const [key, value] of Object.entries(en)) {
      if (!isWikiObjectKey(key)) continue
      if (/\bpages?\b/i.test(value)) {
        failures.push(`en.${key}=${JSON.stringify(value)} uses page/pages (use document/documents)`)
      }
    }
    for (const [key, value] of Object.entries(ko)) {
      if (!isWikiObjectKey(key)) continue
      if (value.includes('페이지')) {
        failures.push(`ko.${key}=${JSON.stringify(value)} uses 페이지 (use 문서)`)
      }
    }
    for (const [key, value] of Object.entries(ja)) {
      if (!isWikiObjectKey(key)) continue
      if (value.includes('ページ')) {
        failures.push(`ja.${key}=${JSON.stringify(value)} uses ページ (use ドキュメント)`)
      }
    }
    expect(failures, failures.join('\n')).toEqual([])
  })

  test('browse.* page means a web page and stays a page', () => {
    // The exclusion in the wiki-noun lock: these are browser tabs, not wiki objects.
    expect(en['browse.tabs']).toMatch(/pages?/i)
    expect(en['browse.closeTab']).toMatch(/page/i)
    expect(ko['browse.closeTab']).toContain('페이지')
    expect(ja['browse.closeTab']).toContain('ページ')
  })
})

describe('GDK-652 Korean issue counters share one unit', () => {
  test('selected-issue counts use the same Korean unit as list.countIssues', () => {
    // list.countIssues / sidebar.issueCount already lock 건. Selected-issue
    // copy (bulk bar, palette triage target) counts the same objects.
    const unitOf = (s: string): 'geon' | 'gae' | 'other' => {
      if (/\{n\}\s*건/.test(s)) return 'geon'
      if (/\{n\}\s*개/.test(s)) return 'gae'
      return 'other'
    }
    const list = ko['list.countIssues']
    const listUnit = unitOf(list)
    expect(listUnit, `list.countIssues=${JSON.stringify(list)}`).toBe('geon')
    for (const key of ['list.selectedCount', 'palette.triageSelected'] as const) {
      expect(
        unitOf(ko[key]),
        `${key}=${JSON.stringify(ko[key])} must use the same unit as list.countIssues=${JSON.stringify(list)}`,
      ).toBe(listUnit)
    }
  })
})

describe('GDK-652 loading verb is one per locale', () => {
  test('Korean Loading-family strings use 불러오는, never 로딩', () => {
    const failures: string[] = []
    for (const key of Object.keys(en) as (keyof typeof en)[]) {
      if (!/^Loading/.test(en[key])) continue
      const value = ko[key]
      if (value.includes('로딩')) {
        failures.push(`${key}=${JSON.stringify(value)} uses 로딩 (use 불러오는)`)
      }
      if (!value.includes('불러오는')) {
        failures.push(`${key}=${JSON.stringify(value)} has no 불러오는`)
      }
    }
    expect(failures, failures.join('\n')).toEqual([])
  })

  test('feed.loading uses the same loading verb and ellipsis as common.loading', () => {
    const failures: string[] = []
    for (const [locale, table] of [
      ['en', en],
      ['ko', ko],
      ['ja', ja],
    ] as const) {
      const common = table['common.loading']
      const feed = table['feed.loading']
      const ellipsis = common.includes('…')
      if (ellipsis && !feed.includes('…')) {
        failures.push(`${locale} feed.loading=${JSON.stringify(feed)} dropped the ellipsis of common.loading`)
      }
      if (locale === 'en' && !/^Loading/.test(feed)) {
        failures.push(`${locale} feed.loading=${JSON.stringify(feed)} must start with Loading`)
      }
      if (locale === 'ko' && !feed.includes('불러오는')) {
        failures.push(`${locale} feed.loading=${JSON.stringify(feed)} must use 불러오는`)
      }
      if (locale === 'ja' && !feed.includes('読み込み')) {
        failures.push(`${locale} feed.loading=${JSON.stringify(feed)} must use 読み込み`)
      }
    }
    expect(failures, failures.join('\n')).toEqual([])
  })
})

describe('GDK-652 Korean history filter uses 필터, not 좁히기', () => {
  test('history.filterPlaceholder and history.filterLabel share 필터 with docs.filter', () => {
    expect(ko['history.filterPlaceholder']).toContain('필터')
    expect(ko['history.filterLabel']).toContain('필터')
    expect(ko['history.filterPlaceholder']).not.toContain('좁히기')
    expect(ko['history.filterLabel']).not.toContain('좁히기')
  })
})

describe('GDK-652 onboarding first-sync copy matches the running-sync verb', () => {
  test('onboarding in-progress copy is sync.busyIssues (ellipsis included)', () => {
    // One owner: the first-sync line is the same event as the freshness chip.
    expect(en['sync.busyIssues']).toMatch(/…$/)
    expect(ko['sync.busyIssues']).toMatch(/…$/)
    expect(ja['sync.busyIssues']).toMatch(/…$/)
    const onboarding = readFileSync(join(WEB_SRC, 'components/shell/Onboarding.svelte'), 'utf8')
    expect(onboarding).toContain("t('sync.busyIssues')")
    expect(onboarding).not.toContain("t('onboarding.syncing')")
  })
})

describe('GDK-1704 ko/ja values are not the en value in disguise', () => {
  // Byte-equality between a ko/ja value and en is untranslated copy —
  // English leaking onto a ko/ja screen — unless the whole value is
  // locale-neutral. The 2026-09-09 census (scratchpad audit/i18n-gaps.mjs,
  // 1303 keys) measured the baseline: ko identical-to-en = 2, ja = 4; the
  // two real ja gaps (`onboarding.token`, `jiraSettings.intro4`) were fixed
  // in this round, the two borderline keys the census flagged
  // (`settings.aboutX`, `settings.memberAccountId`) were translated on the
  // user's call, and everything left lands in the allowlist below with the
  // census's reason. Any NEW byte-equality fails until an entry with a
  // reason is added here — that is the point of the gate.
  //
  // id form is `${locale} ${key}` (keys contain no spaces).
  const ALLOWED_BYTE_EQUAL = new Map<string, string>([
    // ── census exclusions (30): locale-neutral on purpose ──
    ['ko doc.version', 'version glyph v{n}'],
    ['ja doc.version', 'version glyph v{n}'],
    ['ko feed.notifyTitleNoActor', 'placeholders-only ({key} {kind})'],
    ['ja feed.notifyTitleNoActor', 'placeholders-only ({key} {kind})'],
    ['ko field.cs', 'brand/acronym/keycap-only (CS)'],
    ['ja field.cs', 'brand/acronym/keycap-only (CS)'],
    ['ko filter.chipFieldValue', 'placeholders-only ({field}: {value})'],
    ['ja filter.chipFieldValue', 'placeholders-only ({field}: {value})'],
    ['ko list.fieldValue', 'placeholders-only ({field}: {value})'],
    ['ja list.fieldValue', 'placeholders-only ({field}: {value})'],
    ['ko onboarding.sitePlaceholder', 'URL placeholder'],
    ['ja onboarding.sitePlaceholder', 'URL placeholder'],
    ['ko onboarding.sourceJira', 'brand/acronym/keycap-only (Jira)'],
    ['ja onboarding.sourceJira', 'brand/acronym/keycap-only (Jira)'],
    ['ko onboarding.sourceServer', 'product name (Jira Server)'],
    ['ja onboarding.sourceServer', 'product name (Jira Server)'],
    ['ko settings.confluenceTitle', 'brand/acronym/keycap-only (Confluence)'],
    ['ja settings.confluenceTitle', 'brand/acronym/keycap-only (Confluence)'],
    ['ko settings.localeEn', 'endonym — English names itself in English'],
    ['ja settings.localeEn', 'endonym — English names itself in English'],
    ['ko settings.localeJa', 'endonym (日本語)'],
    ['ja settings.localeJa', 'endonym (日本語)'],
    ['ko settings.localeKo', 'endonym (한국어)'],
    ['ja settings.localeKo', 'endonym (한국어)'],
    ['ko settings.none', 'placeholders-only (—)'],
    ['ja settings.none', 'placeholders-only (—)'],
    ['ko settings.runtimeCli', 'CLI command'],
    ['ja settings.runtimeCli', 'CLI command'],
    ['ko terminal.shortcut', 'brand/acronym/keycap-only (Ctrl+`)'],
    ['ja terminal.shortcut', 'brand/acronym/keycap-only (Ctrl+`)'],
    ['ko write.commentShortcut', 'placeholders-only ({mod} ↵)'],
    ['ja write.commentShortcut', 'placeholders-only ({mod} ↵)'],
  ])

  test('a ko or ja value byte-equal to en fails unless allowlisted', () => {
    const failures: string[] = []
    for (const key of Object.keys(en) as MessageKey[]) {
      for (const [locale, table] of [
        ['ko', ko],
        ['ja', ja],
      ] as const) {
        if (table[key] !== en[key]) continue
        if (ALLOWED_BYTE_EQUAL.has(`${locale} ${key}`)) continue
        failures.push(`${locale} ${key} = ${JSON.stringify(en[key])}`)
      }
    }
    expect(failures, failures.join('\n')).toEqual([])
  })

  test('every allowlist entry still names a byte-equal value — no dead entries', () => {
    // The list is a contract, not a junk drawer: once a value is translated
    // (or its key deleted), the entry must go. Otherwise "allowlisted"
    // quietly grows to cover whatever drift lands next.
    const stale: string[] = []
    for (const id of ALLOWED_BYTE_EQUAL.keys()) {
      const space = id.indexOf(' ')
      const locale = id.slice(0, space)
      const key = id.slice(space + 1) as MessageKey
      const table = locale === 'ko' ? ko : ja
      if (!(key in en)) {
        stale.push(`${id}: key no longer exists`)
        continue
      }
      if (table[key] !== en[key]) stale.push(`${id}: values differ — remove the entry`)
    }
    expect(stale, stale.join('\n')).toEqual([])
  })
})

describe('GDK-1588 toast copy ends the same way in every locale', () => {
  // Toasts are one surface; the 2026-09-08 release audit measured 16 keys
  // ending in a terminator and 11 not, identically in all three locales. The
  // key set is derived from the call sites, not listed here, so a new
  // `write.toast(t('…'))` joins the contract the moment it is written.
  // A toast ends in a sentence terminator, an ellipsis (something is still
  // running), or an interpolation / closing paren (the value is the tail).
  const TERMINAL = /(?:[.!?…。]|\}|[)）])$/
  // GDK-1242 re-measure: the surface has three call spellings — write.toast
  // from components, this.toast inside the store, say in sync-now — and the
  // original derivation only read the first, so keys the store raised itself
  // sat outside the contract (write.credSaved et al. ended bare while their
  // siblings terminated). All three spellings now feed the same set.
  // A key that is ALSO a status label somewhere renders as that label first
  // — a period on a pill is the wrong glyph — and is listed here with its
  // other consumer instead.
  const TOAST_LABEL_TWINS = new Map<string, string>([
    ['sync.settledFailed', 'status word: palette label + mirror-status verdict line, not only say()'],
  ])
  test('every toast key, however spelled, ends in a terminator, ellipsis, or value in en, ko and ja', () => {
    const keys = new Set<string>()
    for (const file of walkSourceFiles(WEB_SRC)) {
      const src = readFileSync(file, 'utf8')
      for (const m of src.matchAll(/(?:write|this)\.toast\(\s*t\(\s*'([^']+)'/g)) keys.add(m[1])
      for (const m of src.matchAll(/\bsay\(\s*t\(\s*'([^']+)'/g)) keys.add(m[1])
    }
    expect(keys.size).toBeGreaterThan(20)
    const failures: string[] = []
    for (const key of [...keys].sort()) {
      if (TOAST_LABEL_TWINS.has(key)) continue
      for (const [locale, table] of [['en', en], ['ko', ko], ['ja', ja]] as const) {
        const text = (table as Record<string, string>)[key]
        if (text === undefined) continue // catalog completeness is another test's job
        // A dual-form value (GDK-1947) must end terminated in every form —
        // the bar would otherwise hide a bare singular behind a terminated
        // plural.
        for (const segment of text.split('|')) {
          if (!TERMINAL.test(segment)) failures.push(`${locale} ${key}=${JSON.stringify(segment)}`)
        }
      }
    }
    expect(failures, failures.join('\n')).toEqual([])
  })
})
