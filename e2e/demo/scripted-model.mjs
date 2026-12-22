/*
 * The model behind Claude Code in a --scripted take of the terminal clip.
 *
 * Claude Code itself is real: its screen, its input box, its tools and the
 * gadak commands they run. Only the answers of the model are written down
 * here, so a take needs no login, costs nothing and goes the same way every
 * time. That makes it a test of the pane. It is not a clip of what a model
 * does, and must not be published as one.
 *
 *   node scripted-model.mjs PORT WORKSPACE HTML
 */
import { readFileSync } from 'node:fs'
import { createServer } from 'node:http'

const [port, workspace, html] = process.argv.slice(2)
// Its comment is for readers of the example, and is most of its first screen.
const wall = readFileSync(html, 'utf8').replace(/<!--[\s\S]*?-->\n/, '')
const file = `${workspace}/label-ratio.html`
// The take's workspace is migrated onto the built-in tracker, where the
// fixture's people are known by their ids.
const dana = "assignee = 'demo-dana' and status_category != 'done' order by updated_at desc"

const bash = (command, description) => ({ name: 'Bash', input: { command, description } })
const activity = [
  {
    say: 'Dana Whitfield이 맡은 이슈를 최근에 움직인 순서로 찾아볼게요.',
    use: bash(`gadak sql "select key, status, summary from issues_full where ${dana} limit 8"`, '최근에 움직인 이슈 조회'),
  },
  {
    say: '찾았어요. 옆 목록에 띄울게요.',
    use: bash(`gadak sql --no-header "select key from issues_full where ${dana} limit 20" | gadak views open --keys -`, '목록에 띄우기'),
  },
  {
    say: [
      '목록에 **20건**을 최근에 움직인 순서로 띄웠습니다.',
      '',
      '| 순서 | 볼 것 | 이유 |',
      '|---|---|---|',
      '| 1 | 진행 중인 이슈 | 지금 손이 가 있는 일 |',
      '| 2 | 검토 중인 이슈 | 다른 사람이 기다리는 일 |',
      '| 3 | 아직 시작 전 | 이번 주에 정할 일 |',
      '',
      '- 한글과 English, 日本語가 섞인 줄도 칸이 맞아야 합니다.',
      '- 더 좁혀 보려면 상태나 라벨을 말씀해 주세요. 👍',
    ].join('\n'),
  },
]
const dashboard = [
  { say: '라벨별 비율을 백분율로 그리는 화면을 만들게요.', use: { name: 'Write', input: { file_path: file, content: wall } } },
  {
    say: '이제 저장하고 열게요.',
    use: bash(
      `gadak dashboards save label_ratio --html ${file} --datasource "by_label=sql:select json_each.value as label, count(*) as n from issues_full, json_each(issues_full.labels) group by 1 order by n desc limit 20" && gadak dashboards open label_ratio`,
      '대시보드 저장하고 열기',
    ),
  },
  { say: '라벨별 비율 대시보드를 열었습니다. 이슈가 바뀌면 화면도 따라 바뀝니다.' },
]

const parts = (message) =>
  typeof message.content === 'string' ? [{ type: 'text', text: message.content }] : message.content

/** The step of the script that a conversation has come to. */
function next(messages) {
  let script
  let step = 0
  for (const message of messages) {
    if (message.role !== 'user') continue
    for (const part of parts(message)) {
      if (part.type === 'tool_result') step++
      if (part.type !== 'text' || part.text.startsWith('<')) continue
      const wanted = /대시보드|dashboard|ダッシュボード/i.test(part.text)
        ? dashboard
        : /Dana Whitfield/.test(part.text)
          ? activity
          : undefined
      if (wanted) [script, step] = [wanted, 0]
    }
  }
  return script?.[Math.min(step, script.length - 1)] ?? { say: 'ok' }
}

const pause = (ms) => new Promise((done) => setTimeout(done, ms))

async function answer(request, response) {
  const step = request.tools?.length ? next(request.messages) : { say: 'ok' }
  const content = [{ type: 'text', text: step.say }]
  if (step.use) content.push({ type: 'tool_use', id: `toolu_${Date.now()}`, ...step.use })
  const message = {
    id: `msg_${Date.now()}`, type: 'message', role: 'assistant', model: request.model, content,
    stop_reason: step.use ? 'tool_use' : 'end_turn', stop_sequence: null,
    usage: { input_tokens: 100, output_tokens: 100 },
  }
  if (!request.stream) {
    response.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(message))
    return
  }
  response.writeHead(200, { 'content-type': 'text/event-stream' })
  const send = (type, data) => response.write(`event: ${type}\ndata: ${JSON.stringify({ type, ...data })}\n\n`)
  send('message_start', { message: { ...message, content: [], stop_reason: null } })
  for (const [index, block] of content.entries()) {
    const text = block.type === 'text'
    send('content_block_start', { index, content_block: text ? { type: 'text', text: '' } : { ...block, input: {} } })
    // By characters, not units: half an emoji is not something a model sends.
    const all = [...(text ? block.text : JSON.stringify(block.input))]
    const size = text ? 4 : 400
    for (let at = 0; at < all.length; at += size) {
      const piece = all.slice(at, at + size).join('')
      send('content_block_delta', {
        index,
        delta: text ? { type: 'text_delta', text: piece } : { type: 'input_json_delta', partial_json: piece },
      })
      await pause(35)
    }
    send('content_block_stop', { index })
  }
  send('message_delta', { delta: { stop_reason: message.stop_reason, stop_sequence: null }, usage: { output_tokens: 100 } })
  send('message_stop', {})
  response.end()
}

createServer(async (request, response) => {
  let body = ''
  for await (const chunk of request.setEncoding('utf8')) body += chunk
  const path = request.url.split('?')[0]
  console.log(request.method, path, body.length)
  if (request.method === 'POST' && path === '/v1/messages') return answer(JSON.parse(body), response)
  if (path === '/v1/messages/count_tokens') {
    return response.writeHead(200, { 'content-type': 'application/json' }).end('{"input_tokens":1000}')
  }
  response
    .writeHead(request.method === 'HEAD' ? 200 : 404, { 'content-type': 'application/json' })
    .end('{"type":"error","error":{"type":"not_found_error","message":"scripted model"}}')
}).listen(Number(port), '127.0.0.1', () => console.log('listening', port))
