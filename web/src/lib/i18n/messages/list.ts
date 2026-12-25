/*
 * Issue list, filters, sort, bulk, triage.
 * One key = {en, ko, ja}; omitting a locale is a type error.
 */
import type { Message } from '../types'

export const list = {
  /* ── Filter bar ── */
  'filter.add': {
    en: '+ Filter',
    ko: '+ 필터',
    ja: '+フィルター',
  },
  'filter.properties': {
    en: 'Properties',
    ko: '속성',
    ja: 'プロパティ',
  },
  'filter.quick': {
    en: 'Quick filters',
    ko: '빠른 필터',
    ja: 'クイックフィルター',
  },
  'filter.saveAsView': {
    en: 'Save as view',
    ko: '뷰로 저장',
    ja: 'ビューとして保存',
  },
  'filter.saveServerFailed': {
    en: 'Server save failed — saved in this browser instead.',
    ko: '서버 저장에 실패해 이 브라우저에 저장했습니다.',
    ja: 'サーバー保存に失敗したため、このブラウザに保存しました。',
  },
  'filter.saveDemoLocal': {
    en: 'The demo keeps views in this browser',
    ko: '데모에서는 뷰가 이 브라우저에만 저장됩니다',
    ja: 'デモではビューはこのブラウザに保存されます',
  },
  'filter.clear': {
    en: 'Clear filters',
    ko: '필터 초기화',
    ja: 'フィルターをクリア',
  },
  'list.changedSinceSeen': {
    en: 'Changed since you opened it',
    ko: '연 뒤에 바뀜',
    ja: '開いた後に変更あり',
  },
  'filter.jqlNotAvailable': {
    en: 'JQL needs the app or gadak serve.',
    ko: 'JQL은 앱 또는 gadak serve가 필요합니다.',
    ja: 'JQLにはアプリまたはgadak serveが必要です。',
  },
  'filter.jqlFailed': {
    en: 'Could not reach JQL. Check the connection and try again.',
    ko: 'JQL에 연결하지 못했습니다. 연결을 확인한 뒤 다시 시도하세요.',
    ja: 'JQLに到達できませんでした。接続を確認して再試行してください。',
  },
  'view.copyLink': {
    en: 'Copy link to this view',
    ko: '이 뷰 링크 복사',
    ja: 'このビューのリンクをコピー',
  },
  // GDK-1858: a Jira link that carries the whole view is copied alone, so
  // this toast is the other branch — the app link came along because the
  // Jira address would open a wider list than the view does, and it says
  // which clauses are the reason.
  'filter.jqlCopiedPartial': {
    en: 'Copied the app link too: the Jira link cannot carry {omitted}.',
    ko: 'Jira 링크가 {omitted}을 담지 못해 앱 링크까지 복사했습니다.',
    ja: 'Jiraのリンクは{omitted}を運べないので、アプリのリンクも一緒にコピーしました。',
  },
  // GDK-1861: the emit failed, so there is no origin address at all. Without
  // this the app link was copied under "Copied" — the same words a built-in
  // tracker gets, where copying the app link alone is the right answer. The
  // sentence names the tracker because that is what could not answer.
  'filter.originLinkFailed': {
    en: 'Copied the app link only: {tracker} could not give an address for this view.',
    ko: '앱 링크만 복사했습니다 — {tracker}에서 이 뷰의 주소를 만들지 못했습니다.',
    ja: 'アプリのリンクだけコピーしました。{tracker}でこのビューのアドレスを作れませんでした。',
  },
  'filter.jqlApplied': {
    en: 'JQL filter applied.',
    ko: 'JQL 필터를 적용했습니다.',
    ja: 'JQLフィルターを適用しました。',
  },
  'filter.jqlPartial': {
    en: 'Applied, except: {clauses}',
    ko: '적용했습니다. 그대로 적용하지 못한 절: {clauses}',
    ja: '適用しました。そのまま適用できなかった節: {clauses}',
  },
  'filter.jqlNothing': {
    en: 'No part of this JQL can be applied: {clauses}',
    ko: '이 JQL에는 적용할 수 있는 절이 없습니다: {clauses}',
    ja: 'このJQLには適用できる節がありません: {clauses}',
  },
  'filter.jqlParseFailed': {
    en: 'Could not parse that JQL',
    ko: 'JQL을 해석하지 못했습니다',
    ja: 'そのJQLを解析できませんでした',
  },
  // Catch of emitJql/parseJql: json() throws ApiError on 4xx/5xx, fetch throws
  // on a dead connection. Patterned on write.jiraUnavailable.
  // internal/jql/compile.go ErrNotJQL: URL has no jql= parameter.
  'filter.notJql': {
    en: 'URL has no jql= parameter.',
    ko: 'URL에 jql= 파라미터가 없습니다.',
    ja: 'URLにjql=パラメータがありません。',
  },
  'filter.remove': {
    en: 'Remove filter',
    ko: '필터 제거',
    ja: 'フィルターを削除',
  },
  'filter.viewName': {
    en: 'View name',
    ko: '뷰 이름',
    ja: 'ビュー名',
  },
  'filter.searchField': {
    en: 'Search {field}',
    ko: '{field} 검색',
    ja: '{field}を検索',
  },
  'filter.chipFieldValue': {
    en: '{field}: {value}',
    ko: '{field}: {value}',
    ja: '{field}: {value}',
  },
  // GDK-438 negation chip. {neg} is chipNegWord, split out so the chip can
  // render just that word heavier (vision verdict: polarity must survive a scan).
  'filter.chipFieldValueNot': {
    en: '{field}: {neg} {value}',
    ko: '{field}: {value} {neg}',
    ja: '{field}: {value} {neg}',
  },
  // JQL's != leaves out rows whose field is empty; this chip is that half.
  'filter.chipNotEmpty': {
    en: '{field}: is set',
    ko: '{field}: 값 있음',
    ja: '{field}：値あり',
  },
  'filter.chipNegWord': {
    en: 'not',
    ko: '제외',
    ja: '以外',
  },
  // 件 counts matters, not keys, and "{n} keys" put the number first because
  // English does; Japanese puts the counter after the noun (2026-09-12).
  'filter.chipKeys': {
    en: '{n} key|{n} keys',
    ko: '키 {n}개',
    ja: 'キー{n}件',
  },
  // CLI KeyLimitMessage (internal/jql/keys.go:21) + shown count (GDK-35).
  'filter.keysCapped': {
    en: 'key list has {given} values; the limit is {limit}. Showing {shown} keys.',
    ko: '키 목록에 값이 {given}개입니다. 한도는 {limit}개입니다. {shown}개 키를 표시합니다.',
    ja: 'キー一覧は{given}件です。上限は{limit}件です。{shown}件のキーを表示しています。',
  },
  // GDK-771: every visible axis excludes via the per-value ⊘ (tri-state
  // rows replaced the GDK-438 modal toggle and the GDK-474 "No exclude"
  // caption — that label was noise once negation stopped being project-only).
  'filter.excludeValue': {
    en: 'Exclude {value} (Alt-click)',
    ko: '{value} 제외 (Alt+클릭)',
    ja: '{value}を除外(Alt+クリック)',
  },
  'filter.chipCreatedRange': {
    en: 'Created {from}–{to}',
    ko: '생성 {from}~{to}',
    ja: '作成{from}–{to}',
  },
  'filter.chipUpdatedRange': {
    en: 'Updated {from}–{to}',
    ko: '갱신 {from}~{to}',
    ja: '更新{from}–{to}',
  },
  'filter.chipDueRange': {
    en: 'Due {from}–{to}',
    ko: '기한 {from}~{to}',
    ja: '期限{from}–{to}',
  },
  'filter.chipResolvedRange': {
    en: 'Resolved {from}–{to}',
    ko: '해결 {from}~{to}',
    ja: '解決{from}–{to}',
  },
  'filter.dateFrom': {
    en: 'From',
    ko: '시작',
    ja: '開始',
  },
  'filter.dateTo': {
    en: 'To',
    ko: '끝',
    ja: '終了',
  },
  'filter.flagReopened': {
    en: 'Reopened',
    ko: '재오픈',
    ja: '再オープン',
  },
  'filter.flagUnassigned': {
    en: 'Unassigned',
    ko: '미할당',
    ja: '未割り当て',
  },
  'filter.flagStale': {
    en: 'Stale',
    ko: '정체',
    ja: '滞留',
  },
  'filter.qaBlocking': {
    en: 'Blocking current run',
    ko: '현재 차수 차단',
    ja: '今ランをブロック',
  },
  'filter.qaRetest': {
    en: 'Awaiting retest',
    ko: '재검증 대기',
    ja: '再テスト待ち',
  },
  'filter.qaVerified': {
    en: 'Verified',
    ko: '검증 완료',
    ja: '検証済み',
  },
  'filter.qaLinked': {
    en: 'Linked to current run',
    ko: '현재 차수 연결',
    ja: '今ランにリンク',
  },
  /* ── The phone's "this list" sheet (GDK-1994). The chevron on the list
       heading opens it; the desk has no counterpart, because the desk's
       narrowing is the FilterBar, which authors views. `app.*` for that
       reason — the phone owns that prefix outright, so these do not become
       the twins a web round deletes (catalog.test.ts GDK-1923). They are the
       sheet's own frame: every axis and value inside it is labelled by
       `fieldLabel` and the row's own text, so nothing here names a field. ── */
  'app.narrowTitle': {
    en: 'This list',
    ko: '이 목록',
    ja: 'このリスト',
  },
  'app.narrowSection': {
    en: 'Narrow',
    ko: '좁히기',
    ja: '絞り込む',
  },
  'app.narrowChangeView': {
    en: 'Change view',
    ko: '보기 바꾸기',
    ja: '表示を変える',
  },
  'app.narrowNothing': {
    en: 'Nothing here to narrow by.',
    ko: '좁힐 것이 없습니다.',
    ja: '絞り込めるものがありません。',
  },
  'app.narrowActive': {
    en: 'Narrowed',
    ko: '좁혀진 목록',
    ja: '絞り込み中',
  },
  /* ── View settings menu (GDK-1391): layout / sort / columns / save view ── */
  'view.settings': {
    en: 'View settings',
    ko: '보기 설정',
    ja: '表示設定',
  },
  'sort.label': {
    en: 'Sort',
    ko: '정렬',
    ja: '並べ替え',
  },
  'sort.direction': {
    en: 'Sort direction',
    ko: '정렬 방향',
    ja: '並べ替え方向',
  },
  'sort.updated': {
    en: 'Recently updated',
    ko: '갱신순',
    ja: '最近の更新',
  },
  'sort.created': {
    en: 'Recently created',
    ko: '생성순',
    ja: '最近の作成',
  },
  'sort.due': {
    en: 'Due date',
    ko: '기한순',
    ja: '期限',
  },
  'sort.priority': {
    en: 'Priority',
    ko: '우선순위',
    ja: '優先度',
  },
  'sort.reopenCount': {
    en: 'Reopen count',
    ko: '재오픈수',
    ja: '再オープン回数',
  },
  'sort.relevance': {
    en: 'Relevance',
    ko: '관련도',
    ja: '関連度',
  },
  'sort.keys': {
    en: 'Given order',
    ko: '지정 순서',
    ja: '指定順',
  },
  'sort.desc': {
    en: '↓ Desc',
    ko: '↓ 내림',
    ja: '↓降順',
  },
  'sort.asc': {
    en: '↑ Asc',
    ko: '↑ 오름',
    ja: '↑昇順',
  },
  'columns.exposed': {
    en: 'Visible columns',
    ko: '노출 컬럼',
    ja: '表示する列',
  },
  'columns.defaults': {
    en: 'Defaults',
    ko: '기본값',
    ja: '既定',
  },
  'columns.reset': {
    en: 'Reset to default columns',
    ko: '기본 컬럼으로 되돌리기',
    ja: '既定の列に戻す',
  },
  /* ── List ── */
  'list.countIssues': {
    en: '{n} issue|{n} issues',
    ko: '{n}건',
    ja: '{n}件',
  },
  'list.bodyMatchCount': {
    en: '{n} body match · “{q}”|{n} body matches · “{q}”',
    ko: '본문 일치 {n}건 · ‘{q}’',
    ja: '本文一致{n}件·「{q}」',
  },
  'list.emptyTitle': {
    en: 'No issues',
    ko: '이슈가 없습니다',
    ja: '課題はありません',
  },
  'list.emptyHint': {
    en: 'They will appear here when sync finishes.',
    ko: '동기화가 완료되면 여기 표시됩니다.',
    ja: '同期が終わるとここに表示されます。',
  },
  // GDK-1704: the phone's my-work fallback notes (mobile Issues.svelte) —
  // shown when the serve has no identity or none of the open issues is
  // assigned to this one. The desktop fellBack notes live elsewhere; these
  // are the phone's shorter lines.
  'list.nothingOpenAssigned': {
    en: 'Nothing open is assigned to you.',
    ko: '나에게 할당된 열린 이슈가 없습니다.',
    ja: '自分に割り当てられた未完了の課題はありません。',
  },
  'list.noIdentityFilter': {
    en: 'This serve has no identity to filter by.',
    ko: '이 serve에는 거를 계정 정보가 없습니다.',
    ja: 'このserveには絞り込みに使うアカウント情報がありません。',
  },
  'list.emptyLocalTitle': {
    en: 'No issues yet',
    ko: '아직 이슈가 없습니다',
    ja: '課題はまだありません',
  },
  'list.emptyLocalHint': {
    en: 'The first one is yours to write — c, or New issue in the sidebar.',
    ko: '첫 이슈를 만들어 보세요 — c 키, 또는 사이드바의 새 이슈.',
    ja: '最初の課題を作成しましょう— cキー、またはサイドバーの新規課題。',
  },
  'list.emptyRunSync': {
    en: 'Sync now',
    ko: '지금 동기화',
    ja: '今すぐ同期',
  },
  'list.emptySyncHint': {
    en: 'Or keep the server running with gadak serve for automatic updates.',
    ko: '자동 갱신이 필요하면 gadak serve로 서버를 실행하세요.',
    ja: '自動更新にはgadak serveでサーバーを起動してください。',
  },
  // GDK-835: list-body render crash. Names the next action the way the
  // other list dead ends do — not "Something went wrong".
  'list.renderFailedTitle': {
    en: 'Could not show this list. Retry to load it again.',
    ko: '이 목록을 표시하지 못했습니다. 다시 불러오려면 재시도하세요.',
    ja: 'この一覧を表示できませんでした。再試行して読み込み直してください。',
  },
  'list.renderFailedRetry': {
    en: 'Retry',
    ko: '다시 시도',
    ja: '再試行',
  },
  'list.bodyOnlyTitle': {
    en: 'No issues match — found in body',
    ko: '조건에 맞는 이슈는 없고, 본문에서 찾았습니다',
    ja: '一致する課題はありません—本文で見つかりました',
  },
  'list.bodyOnlyHint': {
    en: 'See the “Body matches” section above.',
    ko: '위 ‘본문 일치’ 섹션을 확인하세요.',
    ja: '上の「本文一致」セクションを見てください。',
  },
  'list.noMatchTitle': {
    en: 'No issues match',
    ko: '조건에 맞는 이슈가 없습니다',
    ja: '一致する課題はありません',
  },
  'list.noMatchHint': {
    en: 'Relax filters or change the search query.',
    ko: '필터를 완화하거나 검색어를 바꿔보세요.',
    ja: 'フィルターを緩めるか、検索語を変えてください。',
  },
  // GDK-1091 A-6: the title above already says nothing matched. This line is
  // the only one with room for a next move, and it used to spend itself
  // restating the title ("No issues match this search."). The move worth
  // naming is the one the reader has not made: the query has only been run
  // over titles and keys so far — Enter runs it over bodies and comments.
  'list.noMatchQueryHint': {
    en: 'Press Enter to search descriptions and comments too.',
    ko: 'Enter를 누르면 본문과 코멘트까지 찾습니다.',
    ja: 'Enterを押すと本文とコメントも検索します。',
  },
  // GDK-478: Enter ran body search and the extra/docs groups are also empty.
  'list.noMatchBodyHint': {
    en: 'No matches in body or comments either.',
    ko: '본문·코멘트에서도 0건입니다.',
    ja: '本文・コメントにも一致はありません。',
  },
  // GDK-1928: the phone palette's in-field clear × — the same affordance the
  // desk labels list.searchClear, deliberately NOT that key: its value says
  // "(Esc)", and a phone has no Esc key to teach. Same word, phone-owned
  // name; list.clearSearch below stays the desk's no-match text CTA and
  // carries these same three values — it is the same affordance, so the
  // reader sees the same word; only the key is the phone's own.
  'app.searchClear': {
    en: 'Clear search',
    ko: '검색 지우기',
    ja: '検索をクリア',
  },
  'list.clearSearch': {
    en: 'Clear search',
    ko: '검색 지우기',
    ja: '検索をクリア',
  },
  'list.select': {
    en: 'Select',
    ko: '선택',
    ja: '選択',
  },
  'list.selectedCount': {
    en: '{n} selected',
    ko: '{n}건 선택',
    ja: '{n}件選択',
  },
  'list.moreCount': {
    en: '+{n} more',
    ko: '외 {n}개',
    ja: 'ほか{n}件',
  },
  'list.commentCount': {
    en: '{n} comment|{n} comments',
    ko: '코멘트 {n}개',
    ja: 'コメント{n}件',
  },
  'list.reopenCount': {
    en: 'Reopened {n}×',
    ko: '재오픈 {n}회',
    ja: '再オープン{n}回',
  },
  'list.reopenCountReason': {
    en: 'Reopened {n}× · {reason}',
    ko: '재오픈 {n}회 · {reason}',
    ja: '再オープン{n}回· {reason}',
  },
  'list.staleDays': {
    en: '{n} day in this status|{n} days in this status',
    ko: '이 상태로 {n}일째',
    ja: 'このステータスで{n}日',
  },
  // Session strip ([list]) — one quiet line above the list saying what
  // changed since the previous session (spec r2-session; THEORY.md "Session
  // start"). G1: the subject is the issues, never the reader — no you/your,
  // no 당신/님 (C3). Singular is its own key (no plural infrastructure).
  'list.sessionSince': {
    en: 'Since last session {ago}',
    ko: '지난 세션 이후 {ago}',
    ja: '前回のセッション以降{ago}',
  },
  'list.sessionChanged': {
    en: '{n} issue changed|{n} issues changed',
    ko: '이슈 {n}건 변경',
    ja: '{n}件の課題が変更',
  },
  // "그중 이 계정 배정 6건" stacked three nouns with no particle between them
  // and called the reader "this account" (Korean review, 2026-09-12). The
  // Japanese had the same shape. Both now say it the way the line is read:
  // of those, the ones that are mine.
  'list.sessionMine': {
    en: '{k} of them assigned here',
    ko: '그중 내게 배정된 {k}건',
    ja: 'うち自分の担当が{k}件',
  },
  // Hover title when the threshold was learned, not set — the row names its
  // rule (G7): what the 85% line is and where it came from.
  // The sample count rides along with the number (G7: the basis is one
  // line, and how many issues a percentile stands on is part of the basis —
  // second literature round, 2026-09-06).
  'list.staleDaysLearned': {
    en: '{n} day in this status — longer than 85% of the {s} issues finished in the last 90 days ({p} days)|{n} days in this status — longer than 85% of the {s} issues finished in the last 90 days ({p} days)',
    ko: '이 상태로 {n}일째 — 최근 90일간 완료된 {s}건의 85%보다 깁니다 ({p}일)',
    ja: 'このステータスで{n}日—直近90日に完了した{s}件の85%より長くかかっています({p}日)',
  },
  // The started-clock twins (2026-09-07): when the mirror knows when work
  // started (started_at), the age is work item age, and the title says so.
  'list.staleDaysStarted': {
    en: '{n} day since work started|{n} days since work started',
    ko: '착수 후 {n}일째',
    ja: '着手から{n}日',
  },
  'list.staleDaysStartedLearned': {
    en: '{n} day since work started — longer than 85% of the {s} issues finished in the last 90 days ({p} days)|{n} days since work started — longer than 85% of the {s} issues finished in the last 90 days ({p} days)',
    ko: '착수 후 {n}일째 — 최근 90일간 완료된 {s}건의 85%보다 깁니다 ({p}일)',
    ja: '着手から{n}日—直近90日に完了した{s}件の85%より長くかかっています({p}日)',
  },
  'list.staleDaysShort': {
    en: '{n}d',
    ko: '{n}일',
    ja: '{n}日',
  },
  'list.createdAt': {
    en: 'Created {time}',
    ko: '생성 {time}',
    ja: '作成{time}',
  },
  'list.dueAt': {
    en: 'Due {date}',
    ko: '기한 {date}',
    ja: '期限{date}',
  },
  'list.categoryTitle': {
    en: 'Category: {label} ({status})',
    ko: '분류: {label} ({status})',
    ja: 'カテゴリ: {label} ({status})',
  },
  'list.categoryFilter': {
    en: 'Filter by category {label}',
    ko: '분류 {label} 필터',
    ja: 'カテゴリ{label}で絞る',
  },
  'list.fieldValue': {
    en: '{field}: {value}',
    ko: '{field}: {value}',
    ja: '{field}: {value}',
  },
  'list.priorityLabel': {
    en: 'Priority {label}',
    ko: '우선순위 {label}',
    ja: '優先度{label}',
  },
  'list.priorityNone': {
    en: 'No priority',
    ko: '우선순위 없음',
    ja: '優先度なし',
  },
  'list.qaBlock': {
    en: 'QA blocked',
    ko: 'QA 차단',
    ja: 'QAブロック',
  },
  'list.qaRetest': {
    en: 'Retest',
    ko: '재검증',
    ja: '再テスト',
  },
  'list.qaDone': {
    en: 'QA done',
    ko: 'QA 완료',
    ja: 'QA完了',
  },
  'list.qaRun': {
    en: 'QA run',
    ko: 'QA 차수',
    ja: 'QAラン',
  },
  'list.qaPending': {
    en: 'QA pending',
    ko: 'QA 대기',
    ja: 'QA待ち',
  },
  'list.searchPlaceholder': {
    en: 'Search this list — key, title, @assignee…',
    ko: '이 목록에서 검색 — 키·제목·@담당자…',
    // Three characters shorter than the literal rendering: at the 1024px
    // search take the input clipped the ko-length string mid-word (@担当|者).
    ja: '一覧を検索—キー・タイトル・@担当者…',
  },
  'list.searchPlaceholderShort': {
    en: 'Search this list…',
    ko: '이 목록에서 검색…',
    ja: 'この一覧を検索…',
  },
  'list.searchHelp': {
    en: 'Searches this list (key, title, assignee, labels). Example: @dana or is:unassigned. Paste JQL to apply it. Enter searches body and comments here.',
    ko: '이 목록을 검색합니다 (키·제목·담당자·라벨). 예: @dana 또는 is:unassigned. JQL을 붙여넣으면 적용됩니다. Enter로 본문·코멘트를 검색합니다.',
    ja: 'この一覧を検索します（キー、タイトル、担当者、ラベル）。例: @danaまたはis:unassigned。JQLを貼ると適用されます。Enterで本文とコメントを検索します。',
  },
  'list.searchHelpShortcuts': {
    en: 'Full syntax is in the keyboard cheat sheet (?)',
    ko: '전체 문법은 키보드 치트시트(?)에 있습니다',
    ja: '構文の全体はキーボードチートシート(?)にあります',
  },
  'list.searchClear': {
    en: 'Clear (Esc)',
    ko: '지우기 (Esc)',
    ja: 'クリア(Esc)',
  },
  'list.searchOpen': {
    en: 'Open with Enter',
    ko: 'Enter로 열기',
    ja: 'Enterで開く',
  },
  'omnibox.issueMissing': {
    en: '{key} is not in the mirror.',
    ko: '캐시에 {key}가 없습니다.',
    ja: '{key}はキャッシュにありません。',
  },
  'list.searchFailed': {
    en: 'Could not search body text. Check the connection and try again.',
    ko: '본문 검색에 실패했습니다. 연결을 확인한 뒤 다시 시도하세요.',
    ja: '本文検索に失敗しました。接続を確認して再試行してください。',
  },
  // GDK-1704: the phone's search idle hint (mobile Search.svelte) — the
  // first thing the tab explains, previously hardcoded English.
  // GDK-1923: renamed out of list.* — only the phone palette renders it, so
  // it sits under the phone-owned prefix (the app.* entries here follow the
  // omnibox.* precedent for a key whose family lives in another file).
  'app.searchIdleHint': {
    en: 'Keys and summaries answer instantly from the {n}-issue snapshot; the server adds comment matches.',
    ko: '키와 요약은 이슈 {n}건의 스냅샷에서 즉시 답하고, 코멘트 일치는 서버가 더합니다.',
    ja: 'キーと要約は{n}件の課題スナップショットから即座に答え、コメントの一致はサーバーが加えます。',
  },
  // A deployment with no server FTS (static snapshot). Not a failure: the
  // network is fine, and title/key search still ran.
  'list.searchBodyUnavailable': {
    en: 'This snapshot searches titles and keys only.',
    ko: '이 스냅샷은 제목과 키만 검색합니다.',
    ja: 'このスナップショットはタイトルとキーだけを検索します。',
  },
  'list.searchRetry': {
    en: 'Retry body search',
    ko: '본문 검색 다시 시도',
    ja: '本文検索を再試行',
  },
  'list.matchInComment': {
    en: 'in a comment',
    ko: '코멘트에서',
    ja: 'コメント内',
  },
  'list.docMatchCount': {
    en: '{n} document · “{q}”|{n} documents · “{q}”',
    ko: '문서 {n}건 · ‘{q}’',
    ja: 'ドキュメント{n}件·「{q}」',
  },
  'list.docOnlyTitle': {
    en: 'No issues match — found in documents',
    ko: '조건에 맞는 이슈는 없고, 문서에서 찾았습니다',
    ja: '一致する課題はありません—ドキュメントで見つかりました',
  },
  'list.docOnlyHint': {
    en: 'See the “Documents” section above.',
    ko: '위 ‘문서’ 섹션을 확인하세요.',
    ja: '上の「ドキュメント」セクションを見てください。',
  },
  /* ── Bulk bar ── */
  'bulk.changeStatus': {
    en: 'Change status',
    ko: '상태 변경',
    ja: 'ステータスを変更',
  },
  'bulk.changePriority': {
    en: 'Change priority',
    ko: '우선순위 변경',
    ja: '優先度を変更',
  },
  'bulk.changeAssignee': {
    en: 'Change assignee',
    ko: '담당자 변경',
    ja: '担当者を変更',
  },
  'bulk.changeLabels': {
    en: 'Change labels',
    ko: '라벨 변경',
    ja: 'ラベルを変更',
  },
  // Why part of the selection will not move, under the status it is about.
  'bulk.cannotMove': {
    en: '{n} cannot go there',
    ko: '{n}개는 이동 불가',
    ja: '{n}件は移動できません',
  },
  'bulk.needsFields': {
    en: '{n} needs required fields|{n} need required fields',
    ko: '{n}개는 필수 항목 입력 필요',
    ja: '{n}件は必須項目の入力が必要',
  },
  'bulk.alreadyThere': {
    en: '{n} already there',
    ko: '{n}개는 이미 이 상태',
    ja: '{n}件はすでにこのステータス',
  },
  'bulk.statusUnread': {
    en: 'Could not check {n} of the selected issues.',
    ko: '선택한 이슈 중 {n}개는 확인하지 못했습니다.',
    ja: '選択した課題のうち{n}件は確認できませんでした。',
  },
  'bulk.resultOk': {
    en: '{n} succeeded',
    ko: '성공 {n}',
    ja: '{n}件成功',
  },
  'bulk.resultFail': {
    en: '{n} failed',
    ko: '실패 {n}',
    ja: '{n}件失敗',
  },
  'bulk.resultSkip': {
    en: '{n} skipped',
    ko: '건너뜀 {n}',
    ja: '{n}件スキップ',
  },
  'bulk.pickLabel': {
    en: 'Choose a label',
    ko: '라벨 선택',
    ja: 'ラベルを選ぶ',
  },
  'bulk.searchLabel': {
    en: 'Type a label',
    ko: '라벨 입력',
    ja: 'ラベルを入力',
  },
  'bulk.onSelection': {
    en: 'On selection',
    ko: '선택한 이슈에',
    ja: '選択に対して',
  },
  'bulk.typeALabel': {
    en: 'Type a label to add',
    ko: '추가할 라벨을 입력하세요',
    ja: '追加するラベルを入力',
  },
  /* ── Keyboard triage ── */
  'triage.commentOn': {
    en: 'Comment on {key}',
    ko: '{key}에 코멘트',
    ja: '{key}にコメント',
  },
  /* ── Board layout (GDK-1175) ── */
  'board.label': {
    en: 'Board',
    ko: '보드',
    ja: 'ボード',
  },
  'board.layout': {
    en: 'Layout',
    ko: '레이아웃',
    ja: 'レイアウト',
  },
  'board.asList': {
    en: 'List',
    ko: '목록',
    ja: '一覧',
  },
  'board.asBoard': {
    en: 'Board',
    ko: '보드',
    ja: 'ボード',
  },
  // The board's sprint scope (GDK-1656).
  // scopeAxis is the visible label, scopeLabel the fuller aria one. "Scope",
  // not "Sprint": the three segments are three slices of the board, only one
  // of which is a sprint, and the axis word must not collide with the active
  // sprint's own name — on this fixture "Sprint Sprint 42" (GDK-1682).
  'board.scopeAxis': {
    en: 'Scope',
    ko: '범위',
    ja: '範囲',
  },
  'board.scopeLabel': {
    en: 'Sprint scope',
    ko: '스프린트 범위',
    ja: 'スプリントの範囲',
  },
  'board.scopeActive': {
    en: 'Active sprint',
    ko: '진행 중인 스프린트',
    ja: '進行中のスプリント',
  },
  'board.scopeBacklog': {
    en: 'Backlog',
    ko: '백로그',
    ja: 'バックログ',
  },
  'board.scopeBacklogHint': {
    en: 'Issues in no sprint',
    ko: '어느 스프린트에도 없는 이슈',
    ja: 'どのスプリントにも入っていない課題',
  },
  'board.scopeAll': {
    en: 'All',
    ko: '전체',
    ja: 'すべて',
  },
  'board.scopeEnds': {
    en: 'ends {date}',
    ko: '{date} 종료',
    ja: '{date}に終了',
  },
  // The sprint strip (GDK-1709). The days line is a sentence, not a "D-6":
  // the abbreviation is a Korean office idiom that neither English nor
  // Japanese readers parse, and the strip has room for the words.
  'board.sprintDaysLeft': {
    en: '{n} day left|{n} days left',
    ko: '{n}일 남음',
    ja: '残り{n}日',
  },
  'board.sprintOneDayLeft': {
    en: '1 day left',
    ko: '하루 남음',
    ja: '残り1日',
  },
  'board.sprintEndsToday': {
    en: 'ends today',
    ko: '오늘 종료',
    ja: '本日終了',
  },
  'board.sprintEndedAgo': {
    en: 'ended {n} day ago|ended {n} days ago',
    ko: '{n}일 전 종료',
    ja: '{n}日前に終了',
  },
  'board.sprintEndedYesterday': {
    en: 'ended yesterday',
    ko: '어제 종료',
    ja: '昨日終了',
  },
  // The bar's basis, on hover (G7). Read left to right in the bar's own order.
  'board.sprintBreakdown': {
    en: 'done {done} · in progress {inprogress} · to do {todo}',
    ko: '완료 {done} · 진행 중 {inprogress} · 할 일 {todo}',
    ja: '完了{done}・進行中{inprogress}・未着手{todo}',
  },
  'board.sprintProgress': {
    en: '{done} of {total} done',
    ko: '{total}건 중 {done}건 완료',
    ja: '{total}件中{done}件が完了',
  },
  'board.sprintPoints': {
    en: '{done} / {total} pt',
    ko: '{done} / {total} 포인트',
    ja: '{done} / {total}ポイント',
  },
  'board.sprintGoal': {
    en: 'Sprint goal',
    ko: '스프린트 목표',
    ja: 'スプリントの目標',
  },
  // The phone's sprint list screen (GDK-1827). The board cluster above is
  // the desk's sprint vocabulary; these five are the phone's own surface —
  // a list of every sprint, not one active sprint's strip. The state words
  // are badges on rows, one word each: sprint.active/sprint.closed in
  // fields.ts are the filter axis' fuller labels ("Active sprint") and
  // never fit a badge.
  'sprints.title': {
    en: 'Sprints',
    ko: '스프린트',
    ja: 'スプリント',
  },
  'sprints.none': {
    en: 'No sprints in this workspace',
    ko: '이 워크스페이스에는 스프린트가 없습니다',
    ja: 'このワークスペースにスプリントはありません',
  },
  'sprints.state.active': {
    en: 'Active',
    ko: '진행 중',
    ja: '進行中',
  },
  'sprints.state.closed': {
    en: 'Closed',
    ko: '완료',
    ja: '完了',
  },
  'sprints.state.future': {
    en: 'Planned',
    ko: '예정',
    ja: '予定',
  },
  // The burn-up sparkline the strip reserves room for (GDK-1710/1752). The
  // title is the hover/AT reading of the two lines — scope and completed on
  // the newest day — because a 200×36 box has no room for a legend and the
  // numbers beside the chart only carry the completed total. The two empty
  // states are the CLI's own sentences (`gadak sprint show`): withheld
  // projection and unplaceable window are different answers, and neither is
  // a flat line.
  'board.burnupTitle': {
    en: 'Burn-up — scope {scope}, completed {done} ({date})',
    ko: '번업 — 범위 {scope}, 완료 {done} ({date})',
    ja: 'バーンアップ—スコープ{scope}、完了{done}（{date}）',
  },
  'board.burnupNoHistory': {
    en: 'This tracker keeps no change history, so the burn-up cannot be drawn.',
    ko: '이 트래커는 변경 기록을 남기지 않아 번업을 그릴 수 없습니다.',
    ja: 'このトラッカーは変更履歴を残さないため、バーンアップを描けません。',
  },
  'board.burnupNoWindow': {
    en: 'This sprint has no start date and no sprint history yet, so there is nothing to draw.',
    ko: '이 스프린트는 시작일도 스프린트 기록도 아직 없어 그릴 것이 없습니다.',
    ja: 'このスプリントには開始日もスプリント履歴もまだないため、描くものがありません。',
  },
  // The carry-over mark on a card and a row (GDK-1711). It counts sprint
  // boundaries crossed, so "2" means the issue is in its third sprint.
  'board.carriedOver': {
    en: 'Carried over from {n} sprint|Carried over from {n} sprints',
    ko: '스프린트 {n}개에서 이월',
    ja: '{n}スプリントから持ち越し',
  },
  'board.carriedOverOnce': {
    en: 'Carried over from one sprint',
    ko: '스프린트 하나에서 이월',
    ja: '1スプリントから持ち越し',
  },
  'board.columnEmpty': {
    en: 'Nothing here',
    ko: '비어 있음',
    ja: '何もありません',
  },
  // The card's way into the shell already on this issue (GDK-1197).
  'board.openShell': {
    en: 'Open this shell',
    ko: '이 셸 열기',
    ja: 'このシェルを開く',
  },
  'board.shellNeeds': {
    en: 'This shell is waiting for you',
    ko: '이 셸이 기다리고 있습니다',
    ja: 'このシェルが待っています',
  },
  'board.shellRunning': {
    en: 'A shell is printing on this issue',
    ko: '이 이슈의 셸이 출력 중입니다',
    ja: 'この課題のシェルが出力中です',
  },
  'board.shellQuiet': {
    en: 'A shell is attached to this issue',
    ko: '이 이슈에 셸이 붙어 있습니다',
    ja: 'この課題にシェルが接続中です',
  },
  // An ambiguous drop: 2+ transitions reach the column (GDK-1176).
  'board.dropChoose': {
    en: 'Choose a transition',
    ko: '전환 선택',
    ja: 'トランジションを選択',
  },
  // The transitions GET never answered, so no transition id exists to attempt
  // and nothing dimmed anything (GDK-1221). Multi-sentence failure copy, so it
  // keeps its periods — the no-period rule is for single-sentence toasts.
  'board.dropTransitionsFailed': {
    en: 'Could not load transitions, so the card cannot move. Check the connection and try again.',
    ko: '전환 목록을 가져오지 못해 카드를 옮길 수 없습니다. 연결을 확인한 뒤 다시 시도하세요.',
    ja: 'トランジションを読み込めなかったため、カードを移動できません。接続を確認して再試行してください。',
  },
} as const satisfies Record<string, Message>
