<script lang="ts">
  /*
   * Detail field rows, driven by the discovered field specs (issues.fieldSpecs).
   * Boards differ in which fields they actually use — a team board may fill 2,
   * a QA board 30+ — so rows render only when this issue carries a value;
   * editable rows stay even when empty (that is how a value gets set). Body-role
   * specs are not rows: DetailPanel renders them as document sections.
   *
   * Editability is owned by GET editmeta (editmeta ∩ allowlist). feature('qa')
   * only hides qa_* display fields; it is not the write gate.
   */
  import { t, fieldLabel } from '../../lib/i18n'
  import type { IssueLite } from '../../lib/types'
  import { feature } from '../../lib/config'
  import { issues } from '../../stores/issues.svelte'
  import { write } from '../../stores/write.svelte'
  import FieldEditor, { type EditorKind } from './FieldEditor.svelte'
  import AssigneePicker from '../write/AssigneePicker.svelte'
  import LabelEditor from '../write/LabelEditor.svelte'
  import { typeChipTint } from '../../stores/ui-tokens.svelte'
  import Section from './Section.svelte'

  let {
    issue,
    developmentOpinion,
  }: {
    issue: IssueLite
    developmentOpinion: string
  } = $props()

  const EDITOR_KINDS: readonly string[] = [
    'option',
    'user',
    'version_array',
    'component_array',
    'multi_option',
    'option-array',
    'text',
    'number',
    'date',
    'parent',
  ]

  interface FieldRow {
    key: string
    label: string
    values: string[]
    /** When set, the row has an editor kind. Actual editability is editmeta. */
    edit?: EditorKind
  }

  function split(value: string | null | undefined): string[] {
    return (value ?? '')
      .split(',')
      .map((part) => part.trim())
      .filter(Boolean)
  }

  /**
   * Jira custom values arrive in their raw API shapes: option `{value}`,
   * version/component `{name}`, user `{displayName}`, arrays of any of those,
   * plain strings, numbers. Normalize everything to display strings.
   */
  function displayValues(v: unknown): string[] {
    if (v == null) return []
    if (Array.isArray(v)) return v.flatMap(displayValues)
    if (typeof v === 'string') return v.trim() ? [v.trim()] : []
    if (typeof v === 'number') return [String(v)]
    if (typeof v === 'boolean') return [v ? 'true' : 'false']
    if (typeof v === 'object') {
      const o = v as Record<string, unknown>
      for (const k of ['value', 'name', 'displayName']) {
        if (typeof o[k] === 'string' && (o[k] as string).trim()) return [o[k] as string]
      }
      return []
    }
    return []
  }

  /** Label: i18n override for well-known aliases, else the Jira display name. */
  function specLabel(alias: string, label: string): string {
    const viaI18n = fieldLabel(alias)
    return viaI18n !== alias ? viaI18n : label || alias
  }

  function isQaDisplayAlias(alias: string): boolean {
    return alias === 'qa_run' || alias === 'qa_suite' || alias === 'qa_impact' || alias.startsWith('qa_')
  }

  function asEditorKind(raw: string | undefined): EditorKind | undefined {
    if (raw && EDITOR_KINDS.includes(raw)) return raw as EditorKind
    return undefined
  }

  // Quiet prefetch so empty editable rows can appear once editmeta answers.
  // Does not open the credential dialog; click still goes through the write gate.
  let prefetchKey = $state('')
  $effect(() => {
    const k = issue.issue_key
    if (!k || prefetchKey === k) return
    prefetchKey = k
    void write.ensureEditMeta(k, { quiet: true })
  })

  const rows = $derived.by<FieldRow[]>(() => {
    const out: FieldRow[] = [
      // System fields every Jira issue can carry.
      {
        key: 'components',
        label: fieldLabel('components'),
        values: issue.components ?? [],
        edit: 'component_array',
      },
      {
        key: 'fix_versions',
        label: fieldLabel('fix_versions'),
        values: issue.fix_versions ?? [],
        edit: 'version_array',
      },
      // Sprint reads only (GDK-1656): moving an issue is `gadak sprint add`,
      // a write with its own re-read; the panel shows where the issue sits.
      {
        key: 'sprint',
        label: fieldLabel('sprint'),
        values: issue.sprint_name ? [issue.sprint_name] : [],
      },
      {
        key: 'duedate',
        label: fieldLabel('due'),
        values: issue.duedate ? [issue.duedate] : [],
        edit: 'date',
      },
      {
        key: 'parent',
        label: fieldLabel('parent'),
        values: issue.parent_key ? [issue.parent_key] : [],
        edit: 'parent',
      },
    ]
    const record = issue as unknown as Record<string, unknown>
    for (const spec of issues.fieldSpecs) {
      if (spec.role === 'body') continue // rendered as a document section
      if (isQaDisplayAlias(spec.alias) && !feature('qa')) continue
      const meta = write.editFieldMeta(issue.issue_key, spec.alias)
      const editable =
        asEditorKind(spec.kind) ?? asEditorKind(meta?.kind as string | undefined)
      out.push({
        key: spec.alias,
        label: specLabel(spec.alias, spec.label),
        values: displayValues(record[spec.alias]),
        edit: editable,
      })
    }
    // Legacy plugin surface (docs/PLUGINS.md): development opinion from enrichments.
    if (developmentOpinion) {
      out.push({
        key: 'development_opinion',
        label: t('field.development_opinion'),
        values: split(developmentOpinion),
      })
    }
    return out
  })

  function rowEditable(row: FieldRow): boolean {
    if (!row.edit) return false
    if (row.key === 'duedate') return true
    return write.editFieldMeta(issue.issue_key, row.key) != null
  }

  const visibleRows = $derived(
    rows.filter((row) => row.values.length > 0 || rowEditable(row)),
  )

  function resultClass(value: string): string {
    const normalized = value.toLowerCase()
    if (normalized === 'pass') return 'bg-status-done/15 text-status-done'
    if (normalized === 'fail') return 'bg-status-reopen/15 text-status-reopen'
    return 'bg-bg-elevated text-text-secondary'
  }
</script>

<!-- One property list (GDK-1337). The header keeps status · priority · reopen;
     everything that describes rather than alarms is a row here, in one label
     column: who, what kind, labels, then the fields the mirror knows about. -->
<Section title={t('detail.details')}>
  <!-- An open editor belongs to one issue; the next issue mounts its own. -->
  {#key issue.issue_key}
    <dl class="grid grid-cols-[116px_minmax(0,1fr)] gap-x-3 gap-y-2 text-micro">
      <div class="contents" data-testid="field-row-assignee">
        <dt class="pt-0.5 text-text-muted">{fieldLabel('assignee')}</dt>
        <dd class="min-w-0 text-text-muted"><AssigneePicker {issue} bare /></dd>
      </div>
      {#if issue.issue_type}
        <div class="contents" data-testid="field-row-issue_type">
          <dt class="pt-0.5 text-text-muted">{fieldLabel('issue_type')}</dt>
          <dd class="min-w-0">
            <span
              class="inline-block max-w-full truncate rounded px-1.5 py-0.5 text-text-secondary"
              style:background={typeChipTint(issue.issue_type_id)}>{issue.issue_type}</span>
          </dd>
        </div>
      {/if}
      <div class="contents" data-testid="field-row-labels">
        <dt class="pt-0.5 text-text-muted">{fieldLabel('labels')}</dt>
        <dd class="min-w-0 text-text-muted"><LabelEditor {issue} bare /></dd>
      </div>
      {#each visibleRows as row (row.key)}
        {@const editable = rowEditable(row)}
        <div
          class="contents"
          data-testid="field-row-{row.key}"
          data-field={row.key}
          data-kind={row.edit ?? ''}
          data-editable={editable ? 'true' : 'false'}
        >
          <dt class="pt-0.5 text-text-muted">{row.label}</dt>
          <dd class="min-w-0">
            {#if editable && row.edit}
              <FieldEditor {issue} field={row.key} kind={row.edit} values={row.values} />
            {:else}
              <span class="flex flex-wrap gap-1">
                <!-- Keyed by position: these are display values with no
                     identity of their own. Two Jira accounts can share a
                     display name, and a value used as its own key then throws
                     each_key_duplicate and blanks the whole panel (#117). -->
                {#each row.values as value, i (i)}
                  <span
                    class="max-w-full break-words rounded px-1.5 py-0.5 {row.key ===
                    'development_test_result'
                      ? resultClass(value)
                      : 'bg-bg-elevated text-text-secondary'}"
                  >{value}</span>
                {/each}
              </span>
            {/if}
          </dd>
        </div>
      {/each}
    </dl>
  {/key}
</Section>
