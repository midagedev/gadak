/*
 * Writes, onboarding, Jira credentials.
 * One key = {en, ko, ja}; omitting a locale is a type error.
 */
import type { Message } from '../types'

export const write = {
  /* ── Write / new issue ── */
  'write.newIssue': {
    en: 'New issue',
    ko: '새 이슈',
    ja: '新しい課題',
  },
  /* The phone files a child under an epic (GDK-1871). Short on purpose: it
     is the label of an icon control in the detail header, read by a screen
     reader, and the noun the two other clients use for the thing created. */
  'write.newChild': {
    en: 'New child',
    ko: '하위 이슈',
    ja: '子課題',
  },
  'write.issueTitle': {
    en: 'Issue title',
    ko: '이슈 제목',
    ja: '課題のタイトル',
  },
  'write.descriptionPlain': {
    en: 'Plain text (line breaks kept)',
    ko: '평문 (줄바꿈 유지)',
    ja: 'プレーンテキスト（改行を保持）',
  },
  'write.searchPersonOptional': {
    en: 'Search name/email (optional)',
    ko: '이름/이메일 검색 (선택)',
    ja: '名前/メールで検索（任意）',
  },
  'write.addLabelOptional': {
    en: 'Add labels (optional)',
    ko: '라벨 추가 (선택)',
    ja: 'ラベルを追加（任意）',
  },
  'write.requiredFields': {
    en: 'Project, type, and title are required.',
    ko: '프로젝트·유형·제목은 필수입니다.',
    ja: 'プロジェクト、タイプ、タイトルは必須です。',
  },
  'write.createRequiresMore': {
    // GDK-533: no longer a warning over a doomed submit — the fields named
    // here have no editor in this dialog, so Create stays disabled.
    en: 'Jira requires {names} for this type, and this dialog has no editor for them — Create stays disabled.',
    ko: 'Jira가 이 유형에 {names}을(를) 요구하는데 이 창에는 입력란이 없습니다. 만들기는 비활성 상태입니다.',
    ja: 'このタイプにはJiraが{names}を要求しますが、このダイアログに入力欄がありません。作成は無効のままです。',
  },
  'write.pickValue': {
    en: 'Pick a value',
    ko: '값 선택',
    ja: '値を選択',
  },
  'write.fileTooLarge': {
    en: 'That file is over the 64 MB limit.',
    ko: '파일이 64MB 제한을 넘습니다.',
    ja: 'ファイルが64MBの上限を超えています。',
  },
  'write.projectRequired': {
    en: 'Pick a project.',
    ko: '프로젝트를 고르세요.',
    ja: 'プロジェクトを選んでください。',
  },
  'write.issueTypeRequired': {
    en: 'Pick an issue type.',
    ko: '유형을 고르세요.',
    ja: '課題タイプを選んでください。',
  },
  'write.priorityRequired': {
    en: 'Pick a priority.',
    ko: '우선순위를 고르세요.',
    ja: '優先度を選んでください。',
  },
  'write.createFailed': {
    en: 'Could not create issue. Try again.',
    ko: '이슈 생성에 실패했습니다. 다시 시도하세요.',
    ja: '課題を作成できませんでした。再試行してください。',
  },
  'write.metaFailed': {
    en: 'Could not load create metadata. Check the connection and try again.',
    ko: '생성 메타를 불러오지 못했습니다. 연결을 확인한 뒤 다시 시도하세요.',
    ja: '作成メタデータを読み込めませんでした。接続を確認して再試行してください。',
  },
  'write.issueCreated': {
    en: 'Created {key}',
    ko: '{key} 이슈를 만들었습니다',
    ja: '{key}を作成しました',
  },
  'write.issueCreatedFilled': {
    en: 'Created {key} · {type} · {project}',
    ko: '{key} · {type} · {project} 이슈를 만들었습니다',
    ja: '{key} · {type} · {project}を作成しました',
  },
  'write.needToken': {
    en: 'Set your personal Jira credentials first.',
    ko: '먼저 개인 Jira 자격증명을 설정하세요.',
    ja: '先に個人のJira資格情報を設定してください。',
  },
  'write.tokenRejected': {
    en: 'Your Jira API token was rejected — replace it with a new personal token.',
    ko: 'Jira API 토큰이 거부되었습니다 — 새 개인 토큰으로 교체하세요.',
    ja: 'Jira API tokenが拒否されました—新しい個人トークンに差し替えてください。',
  },
  // write.go fail() / failJira codes — sentences verified against those call sites.
  'write.jiraUnavailable': {
    en: 'Could not reach Jira. Check the connection and try again.',
    ko: 'Jira에 연결하지 못했습니다. 연결을 확인한 뒤 다시 시도하세요.',
    ja: 'Jiraに到達できませんでした。接続を確認して再試行してください。',
  },
  // GDK-2134: the write went out and no answer came. It may be saved, so this
  // sentence must not say "try again".
  'write.unanswered': {
    en: 'No answer came back, so this may already be saved. Check before you repeat it.',
    ko: '응답을 받지 못했습니다. 이미 저장됐을 수 있으니 확인한 뒤 다시 시도하세요.',
    ja: '応答がありませんでした。すでに保存されている可能性があるため、確認してからやり直してください。',
  },
  'write.workspaceBusy': {
    en: 'Another process is using this workspace. Write through its serve, or close it and retry.',
    ko: '다른 프로세스가 이 워크스페이스를 사용 중입니다. 그 serve를 통해 쓰거나, 닫은 뒤 다시 시도하세요.',
    ja: '別のプロセスがこのワークスペースを使っています。そのserve経由で書くか、閉じて再試行してください。',
  },
  'write.mirrorStale': {
    en: 'The change was saved in Jira, but the local copy could not be refreshed. Do not retry.',
    ko: '변경은 Jira에 저장됐지만 캐시를 갱신하지 못했습니다. 다시 시도하지 마세요.',
    ja: '変更はJiraに保存されましたが、キャッシュを更新できませんでした。再試行しないでください。',
  },
  // GDK-828: the CLI sibling carries the recovery ("check the key, or run
  // `gadak sync`" — cmd/gadak/agent_issue.go); the web write path owes the same
  // next action, in the web's own verb (the freshness chip's sync).
  'write.notFound': {
    en: 'That issue was not found. Check the key, or sync now.',
    ko: '이슈를 찾을 수 없습니다. 키를 확인하거나 지금 동기화하세요.',
    ja: 'その課題は見つかりませんでした。キーを確認するか、今すぐ同期してください。',
  },
  'write.summaryTooLong': {
    en: 'Title cannot be longer than 255 characters.',
    ko: '제목은 255자를 넘을 수 없습니다.',
    ja: 'タイトルは255文字を超えられません。',
  },
  // GDK-828: the create dialog refuses a project the mirror does not carry
  // (write.go: project_not_mirrored) — the recovery is another project, or
  // widening the mirror in the Sources tab.
  'write.projectNotMirrored': {
    // GDK-1323: one word for the local copy inside one flow. ko and ja say it
    // without the loanword at all (2026-09-08: the reader-facing Korean and
    // Japanese call it a cache, never a mirror).
    en: 'That project is not in this cache. Pick a cached project, or add it in Settings → Sources.',
    ko: '이 사본에 없는 프로젝트입니다. 받아 둔 프로젝트를 고르거나 설정 → 소스에서 추가하세요.',
    ja: 'そのプロジェクトはこの手元のコピーにありません。取り込み済みのプロジェクトを選ぶか、設定→ソースで追加してください。',
  },
  // GDK-828: editmeta decides per issue (write.go: field_not_editable fires
  // when the field is absent from this issue's editmeta), so the sentence
  // scopes the refusal to this issue and points at the surfaces that still
  // can change it.
  'write.fieldNotEditable': {
    en: 'That field cannot be edited on this issue. Try another field, or change it in Jira.',
    ko: '이 이슈에서 그 필드는 편집할 수 없습니다. 다른 필드를 쓰거나 Jira에서 변경하세요.',
    ja: 'この課題ではそのフィールドを編集できません。別のフィールドを使うか、Jiraで変更してください。',
  },
  'write.siteRequired': {
    en: 'Set the Jira site in settings first.',
    ko: '먼저 설정에서 Jira 사이트를 지정하세요.',
    ja: '先に設定でJiraサイトを指定してください。',
  },
  'write.transitionFailed': {
    en: 'Could not transition status. Try again.',
    ko: '상태 전환에 실패했습니다. 다시 시도하세요.',
    ja: 'ステータスをトランジションできませんでした。再試行してください。',
  },
  'write.assignFailed': {
    en: 'Could not change assignee. Try again.',
    ko: '담당자 변경에 실패했습니다. 다시 시도하세요.',
    ja: '担当者を変更できませんでした。再試行してください。',
  },
  // GDK-2073: the origin's assignee moved since this cache last saw the
  // issue, so the pick was refused instead of replacing the holder unseen.
  // {name} is the holder's display name, or common.unassigned when nobody
  // holds it; picking again replaces them (the refusal refreshed the row).
  'write.assigneeChanged': {
    en: '{key} was assigned to {name} in the meantime. Pick again to replace them.',
    ko: '그사이 {key}의 담당자가 {name}(으)로 바뀌었습니다. 그래도 바꾸려면 다시 고르세요.',
    ja: 'その間に{key}の担当者が{name}に変わりました。それでも変えるなら、もう一度選んでください。',
  },
  'write.priorityFailed': {
    en: 'Could not change priority. Try again.',
    ko: '우선순위 변경에 실패했습니다. 다시 시도하세요.',
    ja: '優先度を変更できませんでした。再試行してください。',
  },
  'write.prioritiesFailed': {
    en: 'Could not load priorities. Check the connection and try again.',
    ko: '우선순위를 불러오지 못했습니다. 연결을 확인한 뒤 다시 시도하세요.',
    ja: '優先度を読み込めませんでした。接続を確認して再試行してください。',
  },
  'write.changePriority': {
    en: 'Change priority',
    ko: '우선순위 변경',
    ja: '優先度を変更',
  },
  'write.noPriorities': {
    en: 'No priorities on this site.',
    ko: '이 사이트에 우선순위가 없습니다.',
    ja: 'このサイトに優先度はありません。',
  },
  'write.summaryFailed': {
    en: 'Could not rename issue. Try again.',
    ko: '제목 변경에 실패했습니다. 다시 시도하세요.',
    ja: '課題のタイトルを変更できませんでした。再試行してください。',
  },
  'write.editTitle': {
    en: 'Edit title',
    ko: '제목 수정',
    ja: 'タイトルを編集',
  },
  'write.editDescription': {
    en: 'Edit description',
    ko: '설명 수정',
    ja: '説明を編集',
  },
  'write.descriptionFailed': {
    en: 'Could not update description. Try again.',
    ko: '설명 변경에 실패했습니다. 다시 시도하세요.',
    ja: '説明を更新できませんでした。再試行してください。',
  },
  // GDK-2159: the origin's text is not the one the editor was opened with.
  'write.descriptionChanged': {
    en: 'Somebody changed this description in the meantime. Nothing was saved; your text is still here.',
    ko: '그사이 다른 사람이 이 설명을 바꿨습니다. 저장하지 않았고, 쓰던 글은 그대로 있습니다.',
    ja: 'その間に、ほかの人がこの説明を変更しました。まだ保存していません。入力した文章はそのまま残っています。',
  },
  'write.descriptionShowCurrent': {
    en: 'Show the current text',
    ko: '현재 글 보기',
    ja: '現在の文章を見る',
  },
  'write.descriptionHideCurrent': {
    en: 'Hide the current text',
    ko: '현재 글 접기',
    ja: '現在の文章を閉じる',
  },
  'write.descriptionTakeCurrent': {
    en: 'Use the current text',
    ko: '현재 글 가져오기',
    ja: '現在の文章を使う',
  },
  'write.descriptionSaveMine': {
    en: 'Save mine anyway',
    ko: '내 글로 저장',
    ja: '自分の文章で保存',
  },
  'write.descriptionTaken': {
    en: 'The editor has the current text now. Yours is kept until you save or cancel.',
    ko: '현재 글로 바꿨습니다. 쓰던 글은 저장하거나 취소할 때까지 남아 있습니다.',
    ja: '現在の文章に置き換えました。入力していた文章は、保存するかキャンセルするまで残っています。',
  },
  'write.descriptionRestoreMine': {
    en: 'Put my text back',
    ko: '내 글 되돌리기',
    ja: '自分の文章に戻す',
  },
  'write.descriptionFormatWarn': {
    en: 'Placeholders stand for what markdown cannot carry ({loss}). Keep a marker to keep its part; delete it to remove that part. Text between read-only markers cannot be changed here.',
    ko: '마크다운이 담지 못하는 것({loss})은 자리표시자로 서 있습니다. 마커를 두면 그 부분이 남고, 지우면 그 부분이 사라집니다. read-only 마커 사이의 글은 여기서 고칠 수 없습니다.',
    ja: 'Markdownが持てないもの（{loss}）はプレースホルダーとして立っています。マーカーを残せばその部分は残り、消せば消えます。read-onlyマーカーに挟まれた文章は、ここでは変更できません。',
  },
  'write.descriptionAllDropped': {
    en: 'Every placeholder is gone — saving replaces the whole body and drops {loss}.',
    ko: '자리표시자가 모두 없어졌습니다 — 저장하면 본문 전체가 교체되고 {loss} 이(가) 사라집니다.',
    ja: 'プレースホルダーがすべて消えています—保存すると本文全体が置き換わり、{loss}が失われます。',
  },
  'write.saveAsPlain': {
    en: 'Save and drop them',
    ko: '버리고 저장',
    ja: '捨てて保存',
  },
  'write.placeholderRefused': {
    en: 'Not saved: {message}',
    ko: '저장되지 않았습니다: {message}',
    ja: '保存されませんでした: {message}',
  },
  // GDK-1497 A2: the phone's description editor is a plain textarea — when
  // the body holds formatting markdown cannot carry, the 409 format_loss
  // ask is one sentence plus a Replace button (force re-PUT), not the
  // desktop's placeholder-keeping workflow.
  'write.descriptionForceAsk': {
    en: 'This description holds formatting the phone cannot keep. Save anyway?',
    ko: '이 설명에는 폰에서 지킬 수 없는 서식이 들어 있습니다. 서식을 버리고 저장할까요?',
    ja: 'この説明には、この端末では保持できない書式が含まれています。書式を捨てて保存しますか？',
  },
  'write.descriptionReplace': {
    en: 'Replace',
    ko: '서식 버리고 저장',
    ja: '書式を捨てて保存',
  },
  'write.descriptionChanged': {
    en: 'Somebody changed this description while you were editing. Your text is still here.',
    ko: '편집하는 동안 다른 사람이 설명을 바꿨습니다. 입력한 내용은 그대로 있습니다.',
    ja: '編集中にほかの人が説明を変更しました。入力した内容は残っています。',
  },
  'write.descriptionShowCurrent': {
    en: 'Show current text',
    ko: '현재 내용 보기',
    ja: '現在の内容を見る',
  },
  'write.descriptionTakeCurrent': {
    en: 'Use current text',
    ko: '현재 내용 가져오기',
    ja: '現在の内容を使う',
  },
  'write.descriptionSaveMine': {
    en: 'Save mine anyway',
    ko: '내 내용으로 저장',
    ja: '自分の内容で保存',
  },
  'write.previewRefused': {
    en: 'No preview: {message}',
    ko: '미리보기 없음: {message}',
    ja: 'プレビューなし: {message}',
  },
  'write.descriptionDropped': {
    en: 'Saved; removed {dropped}.',
    ko: '{dropped}을(를) 빼고 저장했습니다.',
    ja: '保存しました。{dropped}を削除しました。',
  },
  'write.tabWrite': {
    en: 'Write',
    ko: '쓰기',
    ja: '書き込み',
  },
  'write.tabPreview': {
    en: 'Preview',
    ko: '미리보기',
    ja: 'プレビュー',
  },
  'write.markdownHint': {
    en: 'Markdown — headings, lists, **bold**, `code`, ``` fences',
    ko: '마크다운 — 헤딩, 목록, **굵게**, `코드`, ``` 펜스',
    ja: 'Markdown —見出し、リスト、**太字**、`コード`、```フェンス',
  },
  'write.titleRequired': {
    en: 'Title cannot be empty.',
    ko: '제목은 비울 수 없습니다.',
    ja: 'タイトルを空にはできません。',
  },
  'write.labelsFailed': {
    en: 'Could not update labels. Try again.',
    ko: '라벨 변경에 실패했습니다. 다시 시도하세요.',
    ja: 'ラベルを更新できませんでした。再試行してください。',
  },
  'write.addLabel': {
    en: 'Add a label',
    ko: '라벨 추가',
    ja: 'ラベルを追加',
  },
  'write.addLabelNamed': {
    en: 'Add “{label}”',
    ko: '‘{label}’ 추가',
    ja: '「{label}」を追加',
  },
  'write.removeLabel': {
    en: 'Remove {label}',
    ko: '{label} 제거',
    ja: '{label}を削除',
  },
  'write.editMetaFailed': {
    en: 'Could not load editable fields. Check the connection and try again.',
    ko: '편집 항목을 불러오지 못했습니다. 연결을 확인한 뒤 다시 시도하세요.',
    ja: '編集可能なフィールドを読み込めませんでした。接続を確認して再試行してください。',
  },
  'write.fieldFailed': {
    en: 'Could not update field. Try again.',
    ko: '필드 변경에 실패했습니다. 다시 시도하세요.',
    ja: 'フィールドを更新できませんでした。再試行してください。',
  },
  'write.commentFailed': {
    en: 'Could not post comment. Try again.',
    ko: '코멘트 등록에 실패했습니다. 다시 시도하세요.',
    ja: 'コメントを投稿できませんでした。再試行してください。',
  },
  'write.commentPosted': {
    en: 'Posted comment on {key}',
    ko: '{key}에 코멘트를 등록했습니다.',
    ja: '{key}にコメントを投稿しました。',
  },
  // A landed write announces itself (GDK-1964). The status sentence takes
  // the destination's own name; the field sentence takes the field's label
  // (field.*), the same word the sheet's title and the meta line use.
  'write.statusMoved': {
    en: 'Moved to {status}',
    ko: '이제 {status}입니다.',
    ja: '{status}に移動しました。',
  },
  'write.fieldSaved': {
    en: 'Saved {field}',
    ko: '{field} 저장했습니다.',
    ja: '{field}を保存しました。',
  },
  'write.attachFailed': {
    en: 'Attachment upload failed: {name}',
    ko: '첨부 업로드 실패: {name}',
    ja: '添付のアップロードに失敗しました: {name}',
  },
  'write.credSaved': {
    en: 'Jira credentials saved.',
    ko: 'Jira 자격증명을 저장했습니다.',
    ja: 'Jira資格情報を保存しました。',
  },
  'write.credSaveFailed': {
    en: 'Could not save credentials.',
    ko: '자격증명 저장에 실패했습니다.',
    ja: '資格情報を保存できませんでした。',
  },
  'write.credDeleted': {
    en: 'Jira credentials deleted.',
    ko: 'Jira 자격증명을 삭제했습니다.',
    ja: 'Jira資格情報を削除しました。',
  },
  'write.credDeleteFailed': {
    en: 'Could not delete credentials.',
    ko: '자격증명 삭제에 실패했습니다.',
    ja: '資格情報を削除できませんでした。',
  },
  'write.commentPlaceholder': {
    en: 'Add a comment…',
    ko: '코멘트 추가…',
    ja: 'コメントを追加…',
  },
  'write.commentShortcut': {
    en: '{mod} ↵',
    ko: '{mod} ↵',
    ja: '{mod} ↵',
  },
  'write.commentNeedCredentials': {
    en: 'Set credentials to leave a comment',
    ko: '코멘트를 남기려면 자격증명을 설정하세요',
    ja: 'コメントするには資格情報を設定してください',
  },
  'write.commentPosting': {
    en: 'Posting…',
    ko: '등록 중…',
    ja: '投稿中…',
  },
  'write.commentButton': {
    en: 'Comment',
    ko: '코멘트',
    ja: 'コメント',
  },
  // GDK-1863: the phone restored what you had typed here before the app
  // closed. One muted line under the composer, gone on the first keystroke.
  'write.draftRestored': {
    en: 'Draft restored',
    ko: '임시 저장을 불러왔습니다',
    ja: '下書きを復元しました',
  },
  // GDK-528: comment restriction (Jira family only — the composer draws
  // nothing on built-in/Linear).
  'write.commentVisibilityLabel': {
    en: 'Visible to',
    ko: '공개 범위',
    ja: '公開範囲',
  },
  'write.commentVisibilityEveryone': {
    en: 'Everyone',
    ko: '전체',
    ja: '全員',
  },
  'write.commentVisibilityRole': {
    en: 'A role…',
    ko: '역할…',
    ja: 'ロール…',
  },
  'write.commentVisibilityGroup': {
    en: 'A group…',
    ko: '그룹…',
    ja: 'グループ…',
  },
  'write.commentVisibilityPlaceholder': {
    en: 'Role or group name, e.g. Administrators',
    ko: '역할 또는 그룹 이름, 예: Administrators',
    ja: 'ロールまたはグループ名（例: Administrators）',
  },
  'write.commentVisibilityHint': {
    en: 'This site’s role and group names are not listed here — type the name exactly as Jira has it, or set visibility back to Everyone.',
    ko: '이 사이트의 역할·그룹 이름은 여기에 나오지 않습니다. Jira에 있는 그대로 입력하거나, 공개 범위를 전체로 되돌리세요.',
    ja: 'このサイトのロール名・グループ名はここに出ません。Jiraにある通りに入力するか、公開範囲を全員に戻してください。',
  },
  'write.commentInternal': {
    en: 'Internal (service desk)',
    ko: '내부용(서비스 데스크)',
    ja: '内部用（サービスデスク）',
  },
  'write.commentInternalTitle': {
    en: 'Agents only — service desk customers cannot see this comment.',
    ko: '담당자 전용입니다. 서비스 데스크 고객에게는 보이지 않습니다.',
    ja: '担当者のみ。サービスデスクの顧客には表示されません。',
  },
  'write.removeAttachment': {
    en: 'Remove attachment',
    ko: '첨부 제거',
    ja: '添付を削除',
  },
  'write.attachFile': {
    en: 'Attach file',
    ko: '파일 첨부',
    ja: 'ファイルを添付',
  },
  'write.attachLabel': {
    en: 'Attach',
    ko: '첨부',
    ja: '添付',
  },
  'write.uploading': {
    en: 'Uploading… ({n})',
    ko: '업로드 중… ({n})',
    ja: 'アップロード中… ({n})',
  },
  'write.changeStatus': {
    en: 'Change status',
    ko: '상태 변경',
    ja: 'ステータスを変更',
  },
  'write.noTransitions': {
    en: 'No transitions available.',
    ko: '가능한 전환이 없습니다.',
    ja: '利用できるトランジションはありません。',
  },
  // GDK-1704: the phone's status sheet (mobile Detail.svelte). The web's
  // picker title is write.changeStatus; the phone's sheet says what the
  // finger does, and its empty line names the current status where the
  // web's does not.
  'write.moveStatus': {
    en: 'Move status',
    ko: '상태 이동',
    ja: 'ステータスを移動',
  },
  // The standing line above the transition rows (GDK-1965): one word, the
  // sheet is narrow and the status name beside it says the rest.
  'write.currentStatus': {
    en: 'Now',
    ko: '현재',
    ja: '現在',
  },
  'write.askingServer': {
    en: 'Asking the server…',
    ko: '서버에 묻는 중…',
    ja: 'サーバーに問い合わせ中…',
  },
  'write.noTransitionsFrom': {
    en: 'No transitions available from this status.',
    ko: '이 상태에서 갈 수 있는 전환이 없습니다.',
    ja: 'このステータスから遷移できる先がありません。',
  },
  'write.transitionsFailed': {
    en: 'Could not load transitions.',
    ko: '전환 목록을 불러오지 못했습니다.',
    ja: 'トランジションを読み込めませんでした。',
  },
  'write.assignToMe': {
    en: 'Assign to me',
    ko: '나에게 할당',
    ja: '自分に割り当て',
  },
  'write.changeAssignee': {
    en: 'Change assignee',
    ko: '담당자 변경',
    ja: '担当者を変更',
  },
  'write.pickAssignee': {
    en: 'Choose assignee',
    ko: '담당자 선택',
    ja: '担当者を選ぶ',
  },
  'write.searchNameEmail': {
    en: 'Search name or email',
    ko: '이름 또는 이메일 검색',
    ja: '名前またはメールで検索',
  },
  'write.typeToSearch': {
    en: 'Type a name to search',
    ko: '이름을 입력해 검색하세요',
    ja: '名前を入力して検索',
  },
  'write.userNotFound': {
    en: 'No Jira user found.',
    ko: 'Jira 사용자를 찾지 못했습니다.',
    ja: 'Jiraユーザーが見つかりませんでした。',
  },
  'write.assignSpecifyFailed': {
    en: 'Could not set assignee.',
    ko: '담당자 지정에 실패했습니다.',
    ja: '担当者を設定できませんでした。',
  },
  'write.assigneeLabel': {
    en: 'Assignee',
    ko: '담당자',
    ja: '担当者',
  },
  /* ── Jira key settings ── */
  'jiraSettings.title': {
    en: 'Jira credentials',
    ko: 'Jira 자격증명 설정',
    ja: 'Jira資格情報',
  },
  'jiraSettings.heading': {
    en: 'Personal Jira API token',
    ko: '개인 Jira API 토큰',
    ja: '個人のJira API token',
  },
  'jiraSettings.intro1': {
    en: 'Status transitions, comments, and creating issues run as',
    ko: '상태 전환·코멘트·이슈 생성은',
    ja: 'ステータスのトランジション、コメント、課題の作成は',
  },
  'jiraSettings.intro2': {
    en: 'your Jira account',
    ko: '본인 Jira 계정',
    ja: 'あなたのJiraアカウント',
  },
  'jiraSettings.intro3': {
    en: '. Issue an Atlassian',
    ko: '으로 수행됩니다. Atlassian',
    ja: 'として実行されます。Atlassianの',
  },
  'jiraSettings.intro4': {
    en: 'API token',
    ko: 'API 토큰',
    ja: 'APIトークン',
  },
  // Leading space on purpose: this follows the link element directly. Korean
  // attaches a particle instead and must not have one.
  'jiraSettings.intro5': {
    en: ' and register it here.',
    ko: '을 발급해 등록하세요.',
    ja: 'を発行して、ここに登録してください。',
  },
  'jiraSettings.serverIntro': {
    en: '. Create a personal access token in Jira and register it here.',
    ko: '으로 수행됩니다. Jira에서 개인 액세스 토큰을 만들어 등록하세요.',
    ja: 'として実行されます。Jiraで個人アクセストークンを作成して、ここに登録してください。',
  },
  'jiraSettings.email': {
    en: 'Jira email',
    ko: 'Jira 이메일',
    ja: 'Jiraメール',
  },
  'jiraSettings.tokenReplace': {
    en: '(only when replacing)',
    ko: '(교체 시에만 입력)',
    ja: '（差し替えるときだけ）',
  },
  'jiraSettings.replaceToken': {
    en: 'Replace token',
    ko: '토큰 교체',
    ja: 'トークンを差し替え',
  },
  'jiraSettings.connected': {
    en: 'Connected',
    ko: '연결됨',
    ja: '接続済み',
  },
  'jiraSettings.tokenDots': {
    en: 'Token {hint}',
    ko: '토큰 {hint}',
    ja: 'トークン{hint}',
  },
  'jiraSettings.deleteConfirm': {
    en: 'Click again to delete',
    ko: '한 번 더 누르면 삭제됩니다',
    ja: 'もう一度クリックすると削除します',
  },
  'jiraSettings.verified': {
    en: 'Verified {when}',
    ko: '검증 {when}',
    ja: '検証{when}',
  },
  'jiraSettings.tokenExpires': {
    en: "Expires (from Atlassian's create dialog)",
    ko: '만료일 (Atlassian 발급 화면의 날짜)',
    ja: '有効期限（Atlassianの作成ダイアログの日付）',
  },
  'jiraSettings.tokenExpiresHint': {
    en: 'Optional. Leave blank to assume the default one-year lifetime.',
    ko: '선택. 비우면 기본 수명(1년)으로 가정합니다.',
    ja: '任意です。空欄なら既定の1年寿命とみなします。',
  },

  /* ── Onboarding (first run) ── */
  'onboarding.title': {
    en: 'Set up gadak',
    ko: 'gadak 설정하기',
    ja: 'gadakをセットアップ',
  },
  // GDK-1896: the first sentence names both doors. The old one opened on
  // "your tracker", which told a person with no Jira that gadak needs one.
  'onboarding.intro': {
    en: 'Connect Jira and gadak keeps a cache you can read instantly, even offline. Without Jira, gadak is the tracker. Setup happens here, no terminal needed; the last step is optional.',
    ko: 'Jira를 연결하면 오프라인에서도 바로 읽히는 캐시가 되고, Jira가 없으면 gadak이 곧 트래커가 됩니다. 설정은 여기서 끝나고 터미널은 필요 없습니다. 마지막 단계는 선택입니다.',
    ja: 'Jiraをつなぐと、オフラインでもすぐ読めるキャッシュになります。Jiraがなければgadakがトラッカーです。セットアップはここで完了し、ターミナルは不要です。最後のステップは任意です。',
  },
  'onboarding.stepOf': {
    en: 'Step {n} of 4',
    ko: '{n}/4 단계',
    ja: '{n} / 4ステップ',
  },
  'onboarding.stepCredential': {
    en: 'Connect',
    ko: '연결',
    ja: '接続',
  },
  'onboarding.stepProjects': {
    en: 'Projects',
    ko: '프로젝트',
    ja: 'プロジェクト',
  },
  'onboarding.stepSync': {
    en: 'First sync',
    ko: '첫 동기화',
    ja: '最初の同期',
  },
  'onboarding.site': {
    en: 'Jira site',
    ko: 'Jira 사이트',
    ja: 'Jiraサイト',
  },
  'onboarding.sitePlaceholder': {
    en: 'https://your-team.atlassian.net',
    ko: 'https://your-team.atlassian.net',
    ja: 'https://your-team.atlassian.net',
  },
  'onboarding.email': {
    en: 'Jira account email',
    ko: 'Jira 계정 이메일',
    ja: 'Jiraアカウントのメール',
  },
  'onboarding.token': {
    en: 'API token',
    ko: 'API 토큰',
    ja: 'APIトークン',
  },
  // Atlassian's token page offers three things that look like one, and two of
  // them 401 here: a *scoped* token (which its page recommends first) and an
  // org key from admin.atlassian.com. Naming all three next to the link that
  // leads there is the only place the failure can still be prevented — after
  // the 401 there is nothing left to do but explain it (GDK-98).
  // tools/doc-checks.sh pins this against the `gadak init` prompt, which says
  // the same thing to the same person on the other surface.
  'onboarding.tokenHint': {
    en: 'Stored locally in ~/.gadak/config.json and sent only to your site. Use "Create API token" with no scopes — a user token (ATATT…). A scoped token, or an org key from admin.atlassian.com (ATCTT…), cannot sign in to a site URL.',
    ko: '~/.gadak/config.json에만 저장되고, 당신의 사이트로만 전송됩니다. "Create API token"으로 스코프 없이 만든 사용자 토큰(ATATT…)이 필요합니다. 스코프 토큰이나 admin.atlassian.com의 조직 키(ATCTT…)는 사이트 URL로 로그인할 수 없습니다.',
    ja: '~/.gadak/config.jsonにローカル保存され、あなたのサイトにだけ送られます。「Create API token」でスコープなしのユーザートークン（ATATT…）を使ってください。スコープ付きトークンやadmin.atlassian.comの組織キー（ATCTT…）ではサイトURLにサインインできません。',
  },
  // GDK-1828: the self-hosted form. Server signs in with a personal access
  // token alone, so none of the Cloud token advice above applies to it.
  'onboarding.serverSite': {
    en: 'Jira base URL',
    ko: 'Jira 주소',
    ja: 'JiraのベースURL',
  },
  'onboarding.serverToken': {
    en: 'Personal access token',
    ko: '개인 액세스 토큰',
    ja: '個人アクセストークン',
  },
  'onboarding.serverTokenHint': {
    en: 'Stored locally in ~/.gadak/config.json and sent only to your Jira. Create one in Jira under your profile → Personal Access Tokens.',
    ko: '~/.gadak/config.json에만 저장되고, 당신의 Jira로만 전송됩니다. Jira의 프로필 → Personal Access Tokens에서 만듭니다.',
    ja: '~/.gadak/config.jsonにローカル保存され、あなたのJiraにだけ送られます。Jiraのプロフィール→ Personal Access Tokensで作成します。',
  },
  'onboarding.serverTokenExpires': {
    en: 'Expires (the date Jira shows for the token)',
    ko: '만료일 (Jira가 토큰에 표시하는 날짜)',
    ja: '有効期限（Jiraがトークンに表示する日付）',
  },
  'onboarding.serverTokenExpiresHint': {
    en: 'Optional. With a date, gadak warns you before the token stops working.',
    ko: '선택. 적어 두면 토큰이 만료되기 전에 알려 줍니다.',
    ja: '任意です。入力しておくと、トークンが切れる前にお知らせします。',
  },
  'onboarding.serverHttp': {
    en: 'Over http:// the token travels unencrypted. Use https:// if the server has it.',
    ko: 'http:// 주소로는 토큰이 암호화되지 않고 전송됩니다. 서버가 지원하면 https://를 쓰세요.',
    ja: 'http://ではトークンが暗号化されずに送信されます。サーバーが対応していればhttps://を使ってください。',
  },
  'onboarding.errServerSite': {
    en: 'Enter the address you open Jira at, for example https://jira.example.com',
    ko: 'Jira를 열 때 쓰는 주소를 입력하세요. 예: https://jira.example.com',
    ja: 'Jiraを開くときのアドレスを入力してください。例: https://jira.example.com',
  },
  'onboarding.errServerToken': {
    en: 'A personal access token is required.',
    ko: '개인 액세스 토큰이 필요합니다.',
    ja: '個人アクセストークンが必要です。',
  },
  'onboarding.errServerRejected': {
    en: 'Jira rejected that token. Check that it was copied whole and has not expired.',
    ko: 'Jira가 토큰을 거부했습니다. 끝까지 복사됐는지, 만료되지 않았는지 확인하세요.',
    ja: 'Jiraがそのトークンを拒否しました。最後までコピーされているか、期限が切れていないかを確認してください。',
  },
  'onboarding.errSiteIsServer': {
    en: 'That address is a self-hosted Jira. Choose Jira Server above.',
    ko: '이 주소는 직접 운영하는 Jira입니다. 위에서 Jira Server를 고르세요.',
    ja: 'このアドレスは自社運用のJiraです。上でJira Serverを選んでください。',
  },
  'onboarding.errSiteIsCloud': {
    en: 'That address is an Atlassian Cloud site. Choose Jira above.',
    ko: '이 주소는 Atlassian Cloud 사이트입니다. 위에서 Jira를 고르세요.',
    ja: 'このアドレスはAtlassian Cloudサイトです。上でJiraを選んでください。',
  },
  'onboarding.tokenExpires': {
    en: "Expires (from Atlassian's create dialog)",
    ko: '만료일 (Atlassian 발급 화면의 날짜)',
    ja: '有効期限（Atlassianの作成ダイアログの日付）',
  },
  'onboarding.tokenExpiresHint': {
    en: 'Optional. Leave blank to assume the default one-year lifetime.',
    ko: '선택. 비우면 기본 수명(1년)으로 가정합니다.',
    ja: '任意です。空欄なら既定の1年寿命とみなします。',
  },
  'onboarding.errExpires': {
    en: 'That expiry date is not a date (YYYY-MM-DD).',
    ko: '만료일이 날짜가 아닙니다 (YYYY-MM-DD).',
    ja: 'その有効期限は日付ではありません（YYYY-MM-DD）。',
  },
  'onboarding.tokenLink': {
    en: 'Create an API token',
    ko: 'API 토큰 만들기',
    ja: 'API tokenを作成',
  },
  'onboarding.connect': {
    en: 'Connect',
    ko: '연결',
    ja: '接続',
  },
  'onboarding.connectedAs': {
    en: 'Connected as {name}',
    ko: '{name}으로 연결됨',
    ja: '{name}として接続',
  },
  'onboarding.errRejected': {
    en: 'Jira rejected that email and token. Check both and try again.',
    ko: 'Jira가 이메일/토큰을 거부했습니다. 둘 다 확인하세요.',
    ja: 'Jiraがそのメールとトークンを拒否しました。両方を確認して再試行してください。',
  },
  // Only fires now when the pasted token actually carries the ATCTT prefix
  // (internal/server/onboarding.go rejectedCredentialCode), so this sentence
  // states a fact about the token in the box rather than a possibility.
  'onboarding.errRejectedOrgKey': {
    en: 'Org API keys (ATCTT from admin.atlassian.com) do not work — create a user API token (ATATT) instead.',
    ko: '조직 API 키(admin.atlassian.com의 ATCTT)는 동작하지 않습니다 — 사용자 API 토큰(ATATT)을 만드세요.',
    ja: '組織APIキー（admin.atlassian.comのATCTT）は使えません—代わりにユーザーAPI token（ATATT）を作成してください。',
  },
  // The other rejections are indistinguishable at the server: a scoped token
  // and a mistyped one both come back as a bare 401. So this sentence hands the
  // user the check they can run themselves — which list their token is in.
  'onboarding.errRejectedScoped': {
    en: 'Scoped tokens ("Create API token with scopes") are issued for Atlassian\'s cloud API, not for your site URL — open id.atlassian.com and, if the token you pasted is a scoped one, create one without scopes.',
    ko: '스코프 토큰("Create API token with scopes")은 Atlassian 클라우드 API 용이라 사이트 URL에는 쓸 수 없습니다 — id.atlassian.com에서 확인하고, 붙여넣은 토큰이 스코프 토큰이면 스코프 없는 토큰을 새로 만드세요.',
    ja: 'スコープ付きトークン（「Create API token with scopes」）はAtlassianのクラウドAPI向けで、サイトURLには使えません— id.atlassian.comを開き、貼ったトークンがスコープ付きなら、スコープなしで作り直してください。',
  },
  'onboarding.errSite': {
    en: 'Enter your Jira site URL, for example https://your-team.atlassian.net',
    ko: 'Jira 사이트 URL을 입력하세요. 예: https://your-team.atlassian.net',
    ja: 'JiraサイトURLを入力してください。例: https://your-team.atlassian.net',
  },
  'onboarding.errFields': {
    en: 'Email and API token are both required.',
    ko: '이메일과 API 토큰이 모두 필요합니다.',
    ja: 'メールとAPI tokenの両方が必要です。',
  },
  'onboarding.errConnect': {
    en: 'Could not reach Jira: {message}',
    ko: 'Jira에 연결할 수 없습니다: {message}',
    ja: 'Jiraに到達できませんでした: {message}',
  },
  // Naming the empty case here: leaving the list alone is the choice that
  // keeps working as the site grows, so it must not read like an unfinished
  // form (GDK-99).
  'onboarding.projectsIntro': {
    en: 'Pick the projects to cache, or pick none to cache every project you can see — including ones created later. You can change this in settings.',
    ko: '받아 둘 프로젝트를 고르세요. 하나도 고르지 않으면 볼 수 있는 모든 프로젝트를 받습니다 — 나중에 만들어지는 것까지. 설정에서 바꿀 수 있습니다.',
    ja: '取り込むプロジェクトを選ぶか、何も選ばずに見られるすべてのプロジェクトを取り込みます—あとから作られるものも含みます。設定で変更できます。',
  },
  'onboarding.loadingProjects': {
    en: 'Loading projects…',
    ko: '프로젝트 불러오는 중…',
    ja: 'プロジェクトを読み込み中…',
  },
  'onboarding.errProjects': {
    en: 'Could not list projects: {message}',
    ko: '프로젝트 목록을 가져오지 못했습니다: {message}',
    ja: 'プロジェクトを一覧できませんでした: {message}',
  },
  'onboarding.projectsTruncated': {
    en: 'Showing the first {n} project; add any others in settings.|Showing the first {n} projects; add any others in settings.',
    ko: '앞쪽 {n}개만 표시했습니다. 나머지는 설정에서 추가하세요.',
    ja: '先頭{n}件のプロジェクトを表示しています。残りは設定で追加してください。',
  },
  'onboarding.noProjects': {
    en: 'This account cannot browse any project on that site.',
    ko: '이 계정이 조회할 수 있는 프로젝트가 없습니다.',
    ja: 'このアカウントはそのサイトのプロジェクトを閲覧できません。',
  },
  'onboarding.noProjectsChecklist': {
    en: 'Check: the site URL is correct, the account has Browse Projects, and you are not using an org admin key.',
    ko: '확인: 사이트 URL이 맞고, Browse Projects 권한이 있으며, 조직 관리자 키가 아닌지.',
    ja: '確認:サイトURLが正しく、アカウントにBrowse Projectsがあり、組織管理者キーを使っていないこと。',
  },
  'onboarding.noProjectsManual': {
    en: 'You can type project keys manually in settings.',
    ko: '설정에서 프로젝트 키를 직접 입력할 수 있습니다.',
    ja: '設定でプロジェクトキーを手入力できます。',
  },
  'onboarding.selectAll': {
    en: 'Select all',
    ko: '전체 선택',
    ja: 'すべて選択',
  },
  'onboarding.selectNone': {
    en: 'Select none',
    ko: '선택 해제',
    ja: '選択を解除',
  },
  'onboarding.selectedCount': {
    en: '{n} selected',
    ko: '{n}건 선택',
    ja: '{n}件選択',
  },
  'onboarding.startSync': {
    en: 'Start first sync',
    ko: '첫 동기화 시작',
    ja: '最初の同期を開始',
  },
  'onboarding.errSaveProjects': {
    en: 'Could not save the project list: {message}',
    ko: '프로젝트 목록을 저장하지 못했습니다: {message}',
    ja: 'プロジェクト一覧を保存できませんでした: {message}',
  },
  'onboarding.syncStarting': {
    en: 'Starting…',
    ko: '시작 중…',
    ja: '開始中…',
  },
  'onboarding.syncDone': {
    en: 'Cached {n} issue.|Cached {n} issues.',
    ko: '{n}건 받았습니다.',
    ja: '{n}件を取り込みました。',
  },
  'onboarding.syncServeHint': {
    en: 'For automatic updates later, run gadak serve (or use Sync now from the sidebar).',
    ko: '이후 자동 갱신은 gadak serve로 서버를 실행하거나 사이드바의 지금 동기화를 쓰세요.',
    ja: '以降の自動更新にはgadak serveを実行するか、サイドバーの「今すぐ同期」を使ってください。',
  },
  /* Step 4 — optional. The mirror is full; this is where it gets a second reader. */
  'onboarding.stepAgent': {
    en: 'Connect an agent',
    ko: '에이전트 연결',
    ja: 'エージェントを接続',
  },
  'onboarding.stepOptional': {
    en: 'Optional',
    ko: '선택',
    ja: '任意',
  },
  'onboarding.agentIntro': {
    en: 'Your local copy is filled. The last choice is what reads it.',
    ko: '로컬 사본이 채워졌습니다. 이제 이걸 무엇으로 읽을지만 고르면 됩니다.',
    ja: 'ローカルコピーは埋まりました。最後の選択は、それを何で読むかです。',
  },
  'onboarding.agentWhy': {
    en: 'This app is one reader. The other is your coding agent — one command lets it query the local copy directly, without going back to Jira.',
    ko: '지금 보고 있는 앱이 리더 하나이고, 다른 하나는 당신의 코딩 에이전트입니다. 명령 한 줄이면 에이전트가 Jira를 다시 거치지 않고 이 로컬 사본에 직접 질의합니다.',
    ja: 'このアプリがリーダーのひとつです。もうひとつはコーディングエージェントです—コマンドひとつで、Jiraに戻らずローカルコピーへ直接問い合わせられます。',
  },
  'onboarding.agentCommandsLabel': {
    en: 'Register gadak with your agent',
    ko: '에이전트에 gadak 등록하기',
    ja: 'エージェントにgadakを登録',
  },
  'onboarding.agentCommandsHint': {
    en: 'Run it in a terminal — your agent is a CLI, so you already have one.',
    ko: '터미널에서 실행하세요 — 에이전트 자체가 CLI라 이미 하나 열려 있습니다.',
    ja: 'ターミナルで実行してください—エージェント自体がCLIなので、すでにひとつ開いています。',
  },
  'onboarding.agentSkillCaption': {
    en: 'Claude Code — installs a skill that teaches it the schema and the queries. No server; it loads only when a question needs it.',
    ko: 'Claude Code — 스키마와 쿼리 패턴을 알려 주는 스킬을 설치합니다. 서버가 필요 없고, 질문이 생길 때만 로드됩니다.',
    ja: 'Claude Code —スキーマとクエリを教えるスキルをインストールします。サーバーは不要で、質問が必要になったときだけ読み込みます。',
  },
  'onboarding.agentMcpCaption': {
    en: 'Or register an MCP server. claude registers with Claude Code; claude-desktop writes Claude Desktop\'s config; cursor and codex print config to paste:',
    ko: '또는 MCP 서버로 등록 — 셸이 없는 호스트(Claude Desktop)를 위한 경로입니다. claude는 등록까지 대신 하고, cursor·codex는 붙여넣을 설정을 출력합니다:',
    ja: 'またはMCPサーバーを登録—シェルのないホスト（Claude Desktop）向けです。claudeは自分で登録し、cursorとcodexは貼り付ける設定を出力します:',
  },
  'onboarding.agentNoCli': {
    en: 'No gadak in your terminal? In the desktop app: Settings → Integrations.',
    ko: '터미널에 gadak가 없나요? 데스크톱 앱의 설정 → 연동에서 설치하세요.',
    ja: 'ターミナルにgadakがありませんか?デスクトップアプリでは設定→連携です。',
  },
  'onboarding.agentDocsSetup': {
    en: 'Agent setup',
    ko: '에이전트 설정',
    ja: 'エージェントのセットアップ',
  },
  'onboarding.agentDocsRecipes': {
    en: 'Query recipes',
    ko: '질의 레시피',
    ja: 'クエリのレシピ',
  },
  'onboarding.agentDone': {
    en: 'Open the app',
    ko: '앱 열기',
    ja: 'アプリを開く',
  },
  'onboarding.agentSkip': {
    en: 'Skip for now',
    ko: '나중에 하기',
    ja: '今はスキップ',
  },
  'onboarding.errSync': {
    en: 'Sync failed: {message}',
    ko: '동기화 실패: {message}',
    ja: '同期失敗: {message}',
  },
  'onboarding.back': {
    en: 'Back',
    ko: '뒤로',
    ja: '戻る',
  },
  'onboarding.switchAccount': {
    en: 'Use a different account',
    ko: '다른 계정으로 연결',
    ja: '別のアカウントを使う',
  },
  'onboarding.openSettings': {
    en: 'Open settings',
    ko: '설정 열기',
    ja: '設定を開く',
  },
  'onboarding.cliHint': {
    en: 'The same setup is available as gadak init in a terminal.',
    ko: '같은 설정을 터미널에서 gadak init으로도 할 수 있습니다.',
    ja: '同じセットアップはターミナルのgadak initでもできます。',
  },
  // GDK-247: PUT onboarding/connect/ 409 standalone_data_present. Facts match
  // cmd/gadak/init.go's ReplaceRefusedError sentence (via workspace.RefuseReplace).
  'onboarding.builtInBlocked': {
    en: 'This workspace holds {n} issue or document that originated here, in the built-in tracker. They exist only here — no Jira site has a copy. Converting this workspace deletes them from this local copy.|This workspace holds {n} issues or documents that originated here, in the built-in tracker. They exist only here — no Jira site has a copy. Converting this workspace deletes them from this local copy.',
    ko: '이 워크스페이스에는 내장 트래커에서 만들어진 이슈 또는 문서가 {n}개 있습니다. 여기에만 존재하며 어떤 Jira 사이트에도 사본이 없습니다. 이 워크스페이스를 전환하면 이 로컬 사본에서 그것들이 삭제됩니다.',
    ja: 'このワークスペースには組み込みトラッカーで作られた課題またはドキュメントが{n}件あります。ここにしか存在せず、どのJiraサイトにもコピーはありません。このワークスペースを変換すると、それらはこのローカルコピーから削除されます。',
  },
  'onboarding.builtInPersist': {
    en: 'Tracker data file: {path}',
    ko: '트래커 데이터 파일: {path}',
    ja: 'トラッカーのデータファイル: {path}',
  },
  'onboarding.builtInOtherWorkspace': {
    en: 'Connect the site in a separate workspace: gadak --workspace <name> init (list workspaces with gadak workspaces).',
    ko: '사이트는 별도 워크스페이스에 연결하세요: gadak --workspace <name> init (워크스페이스 목록은 gadak workspaces).',
    ja: 'サイトは別のワークスペースで接続してください: gadak --workspace <name> init（一覧はgadak workspaces）。',
  },
  'onboarding.builtInReplaceConfirm': {
    en: 'Replace this workspace anyway. Converting deletes these issues or documents from this local copy.',
    ko: '그래도 이 워크스페이스를 교체합니다. 전환하면 이 로컬 사본에서 이 이슈 또는 문서들이 즉시 삭제됩니다.',
    ja: 'それでもこのワークスペースを置き換えます。変換するとこれらの課題またはドキュメントはこのローカルコピーから削除されます。',
  },
  'onboarding.builtInReplace': {
    en: 'Replace and connect',
    ko: '교체하고 연결',
    ja: '置き換えて接続',
  },
  // GDK-377: the no-tracker front door on step 1. POST onboarding/standalone
  // seeds the same workspace `gadak init --local` makes.
  'onboarding.builtInIntro': {
    en: 'No account? The built-in tracker keeps issues on this machine — one click, and you start here.',
    ko: '계정이 없나요? 내장 트래커가 이 머신에 이슈를 보관합니다 — 클릭 한 번으로 여기서 시작합니다.',
    ja: 'アカウント不要—組み込みトラッカーが課題をこのマシンに保持します。クリックひとつでここから始められます。',
  },
  'onboarding.builtInStart': {
    en: 'Start with the built-in tracker',
    ko: '내장 트래커로 시작',
    ja: '組み込みトラッカーで始める',
  },
  // 409 workspace_connected: the server names the same fact handleConnect's
  // refusals do — origin switch is a new workspace, not a settings edit.
  'onboarding.builtInConnected': {
    en: 'This workspace is already connected to a Jira site. Switching to another tracker means starting a new workspace — the CLI does that: gadak --workspace <name> init --local.',
    ko: '이 워크스페이스는 이미 Jira 사이트에 연결되어 있습니다. 다른 트래커로 바꾸는 것은 새 워크스페이스를 시작하는 일입니다 — CLI로 할 수 있습니다: gadak --workspace <name> init --local.',
    ja: 'このワークスペースはすでにJiraサイトに接続されています。別のトラッカーへの切り替えは新しいワークスペースを作ることです— CLIで行えます: gadak --workspace <name> init --local。',
  },
  // GDK-1287: step 1 opens on this question; the three answers share one layer.
  'onboarding.whereQuestion': {
    en: 'Where do your issues live?',
    ko: '이슈가 어디에 있나요?',
    ja: '課題はどこにありますか?',
  },
  'onboarding.sourceJira': {
    en: 'Jira',
    ko: 'Jira',
    ja: 'Jira',
  },
  'onboarding.sourceJiraAux': {
    en: 'Atlassian Cloud site',
    ko: 'Atlassian Cloud 사이트',
    ja: 'Atlassian Cloudサイト',
  },
  'onboarding.sourceServer': {
    en: 'Jira Server',
    ko: 'Jira Server',
    ja: 'Jira Server',
  },
  'onboarding.sourceServerAux': {
    en: 'Data Center, self-hosted',
    ko: 'Data Center, 직접 운영',
    ja: 'Data Center、自社運用',
  },
  'onboarding.sourceBuiltin': {
    en: 'Built-in tracker',
    ko: '내장 트래커',
    ja: '組み込みトラッカー',
  },
  'onboarding.sourceBuiltinAux': {
    en: 'gadak keeps the issues',
    ko: 'gadak이 이슈를 직접 보관',
    ja: 'gadakが課題を保管',
  },
  'onboarding.sourcePaired': {
    en: 'Paired',
    ko: '페어링됨',
    ja: 'ペアリング済み',
  },
  'onboarding.sourcePairedAux': {
    en: "another machine's gadak",
    ko: '다른 기기의 gadak',
    ja: '別のマシンのgadak',
  },
  // The paired door opens Settings → Workspaces: pairing registers the other
  // machine's gadak as a new named workspace here (no route binds this one).
  'onboarding.pairedIntro': {
    en: 'Paste the pairing code from `gadak pairing mint` on the other machine. It is registered as a new workspace here, under a name you choose.',
    ko: '다른 기기에서 `gadak pairing mint`가 출력한 페어링 코드를 붙여넣으세요. 직접 정한 이름의 새 워크스페이스로 여기에 등록됩니다.',
    ja: '別のマシンで`gadak pairing mint`が出力したペアリングコードを貼り付けます。自分で決めた名前の新しいワークスペースとしてここに登録されます。',
  },
  'onboarding.pairedOpen': {
    en: 'Open Settings → Workspaces',
    ko: '설정 → 워크스페이스 열기',
    ja: '設定→ワークスペースを開く',
  },
  'onboarding.errBuiltIn': {
    en: 'Could not start the workspace: {message}',
    ko: '워크스페이스를 시작하지 못했습니다: {message}',
    ja: 'ワークスペースを開始できませんでした: {message}',
  },
  // GDK-1150: the phone transition sheet's blocked-row tail. ko/ja are en
  // placeholders until the lead writes them (ALLOWED_BYTE_EQUAL entry in
  // catalog.test.ts).
  'write.transitionNeedsFields': {
    en: 'needs fields — use desktop',
    ko: '입력할 항목이 있습니다 — 데스크톱에서',
    ja: '入力項目があります—デスクトップで',
  },
} as const satisfies Record<string, Message>
