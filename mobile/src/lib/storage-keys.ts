// The names of what this page keeps in the browser, in one place: the store,
// drafts.ts and list-store.ts must agree on them. The page belongs to one serve,
// so its origin already keeps two serves apart.

export const CACHE_KEY = 'gadak.snapshot'
export const VIEWS_KEY = 'gadak.views'
export const PAGES_KEY = 'gadak.pages'
/** The sprint line's rows (GDK-1867). */
export const SPRINTS_KEY = 'gadak.sprints'
export const SCOPE_KEY = 'gadak.issues.scope'
export const DRAFTS_KEY = 'gadak.drafts.v1'
/** The site's own custom fields (GDK-1870): their labels and order. */
export const FIELD_SPECS_KEY = 'gadak.field-specs'
/** The name a person typed in Settings (GDK-1973). */
export const ACTOR_NAME_KEY = 'gadak.actorName'
export const RECENTS_KEY = 'gadak.search.recents'
