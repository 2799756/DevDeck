const assert = require('node:assert/strict')
const { test } = require('node:test')
const { readFileSync } = require('node:fs')
const { runInNewContext } = require('node:vm')
const { transformSync } = require('esbuild')

// 加载纯前端 format.ts 模块用于独立单元测试。
function loadFormat() {
  const mod = { exports: {} }
  const code = transformSync(readFileSync(require.resolve('./format.ts'), 'utf8'), { loader: 'ts', format: 'cjs' }).code
  runInNewContext(code, { exports: mod.exports, module: mod })
  return mod.exports
}

test('文件图标按目录、特殊文件名和扩展名分色', () => {
  const { fileIconTone } = loadFormat()
  assert.equal(fileIconTone('src', true), 'amber')
  assert.equal(fileIconTone('agents.go', false), 'cyan')
  assert.equal(fileIconTone('agents_test.go', false), 'green')
  assert.equal(fileIconTone('panel.test.cjs', false), 'green')
  assert.equal(fileIconTone('AGENTS.md', false), 'purple')
  assert.equal(fileIconTone('components', true), 'amber')
  assert.equal(fileIconTone('App.VUE', false), 'green')
  assert.equal(fileIconTone('main.js', false), 'amber')
  assert.equal(fileIconTone('vite.config.js', false), 'purple')
  assert.equal(fileIconTone('package.json', false), 'red')
  assert.equal(fileIconTone('unknown', false), 'slate')
})

test('highlightCode 与 renderMarkdown 支持安全语法高亮与长代码块折叠', () => {
  const { renderMarkdown, highlightCode } = loadFormat()
  const goHtml = highlightCode('func main() {\n\t// 注释\n\tmsg := "<script>x</script>"\n\treturn 42\n}', 'go')
  assert.match(goHtml, /<span class="tok-kw">func<\/span>/)
  assert.match(goHtml, /<span class="tok-com">\/\/ 注释<\/span>/)
  assert.match(goHtml, /&lt;script&gt;x&lt;\/script&gt;/)
  assert.doesNotMatch(goHtml, /<script>/)
  assert.match(goHtml, /<span class="tok-num">42<\/span>/)

  const diffHtml = highlightCode('@@ -1,2 +1,2 @@\n-old\n+new', 'diff')
  assert.match(diffHtml, /tok-del/)
  assert.match(diffHtml, /tok-add/)

  // 超过 18 行的代码块默认折叠并提供展开按钮。
  const longLines = Array.from({ length: 22 }, (_, i) => `const x${i} = ${i}`).join('\n')
  const md = '```ts\n' + longLines + '\n```'
  const rendered = renderMarkdown(md)
  assert.match(rendered, /codeBlock isCollapsed/)
  assert.match(rendered, /data-toggle-code="22"/)
  assert.match(rendered, /展开全部 \(22 行\)/)
})

test('renderAnsiLogs 支持错误聚合、重复折叠、等级筛选与文件路径定位链接', () => {
  const { renderAnsiLogs } = loadFormat()
  const raw = [
    'INFO server started',
    'WARN disk usage 82%',
    '2026-12-15 10:00:01 ERROR failed at workbench.go:142',
    '2026-12-15 10:00:02 ERROR failed at workbench.go:142',
    '2026-12-15 10:00:03 ERROR failed at workbench.go:142',
    'INFO done',
  ].join('\n')

  const folded = renderAnsiLogs(raw, '', false, 2500, { foldDuplicates: true, linkFiles: true })
  assert.equal(folded.errorCount, 3)
  assert.equal(folded.warnCount, 1)
  assert.equal(folded.errorGroups.length, 1)
  assert.equal(folded.errorGroups[0].count, 3)
  assert.match(folded.html, /logRepeatTag">×3<\/span>/)
  assert.match(folded.html, /data-open-file="workbench\.go"/)
  assert.match(folded.html, /data-open-line="142"/)

  const warnPlus = renderAnsiLogs(raw, '', false, 2500, { levelFilter: 'warn' })
  assert.equal(warnPlus.matched, 4)

  const infoOnly = renderAnsiLogs(raw, '', false, 2500, { levelFilter: 'info' })
  assert.equal(infoOnly.matched, 2)
})

test('renderAnsiLogs 支持 Python 堆栈定位与按时间窗口筛选（保留续行堆栈）', () => {
  const { renderAnsiLogs } = loadFormat()
  const now = new Date(2026, 11, 15, 14, 30, 0).getTime()
  const raw = [
    '2026-12-15 13:00:00 ERROR old crash',
    '  at old.go:10',
    '2026-12-15 14:26:10 ERROR traceback failed',
    '  File "app/worker.py", line 88, in run',
    '    raise ValueError("bad")',
  ].join('\n')

  const recent = renderAnsiLogs(raw, '', false, 2500, { linkFiles: true, sinceMinutes: 10, nowMs: now })
  assert.equal(recent.matched, 3)
  assert.doesNotMatch(recent.plain, /old crash/)
  assert.match(recent.plain, /ValueError/)
  assert.match(recent.html, /data-open-file="app\/worker\.py"/)
  assert.match(recent.html, /data-open-line="88"/)
})

test('本地图片支持两种链接、Windows 路径和并排预览', () => {
  const { renderMarkdown } = loadFormat()
  const html = renderMarkdown('[浅色](C:/Temp/demo.png) · ![深色](C:\\Temp\\a b (2).PNG)\n![](./图片.jpg)', 7)
  assert.equal((html.match(/class="chatPreview"/g) || []).length, 3)
  assert.match(html, /session=7&amp;path=C%3A%2FTemp%2Fdemo.png/)
  assert.doesNotMatch(html, /<br>| · /)
  assert.doesNotMatch(renderMarkdown('`![代码](a.png)` [外部](../bad.png) [网址](https://example.org/x.png)'), /<img/)
})

test('本机文件 URI 显示可点击标题且不会自动加载外部图片', () => {
  const { renderMarkdown } = loadFormat()
  const html = renderMarkdown('[点击查看高清长图](file:///C:/Users/27997/Desktop/222.png)')
  assert.match(html, /data-local-file="C:\/Users\/27997\/Desktop\/222.png"[^>]*>点击查看高清长图<\/button>/)
  assert.doesNotMatch(html, /file:|<img|href=/)
  assert.match(renderMarkdown('[打开](file://localhost/D:/%E5%9B%BE%20(1)%26.pdf)'), /data-local-file="D:\/图 \(1\)&amp;.pdf"/)
  for (const path of ['//server/share/a.png', '///C:/%2E%2E/a.png', '///C:/%22x.png', '///C:/%ZZ.png']) {
    assert.doesNotMatch(renderMarkdown('[打开](file:' + path + ')'), /<button|href=|<img/)
  }
})

test('聊天文件名和绝对路径显示链接，命令、网址和代码块保持原样', () => {
  const {renderMarkdown} = loadFormat()
  const html = renderMarkdown('已写入 AGENTS.md，查看 `workbench/chat.ts`。打开 D:\\DevDeck\\build\\run\\DevDeck-Lite.exe。')
  assert.match(html, /data-project-file="AGENTS.md"[^>]*>AGENTS.md<\/button>/)
  assert.match(html, /data-project-file="workbench\/chat.ts"/)
  assert.match(html, /data-local-file="D:\/DevDeck\/build\/run\/DevDeck-Lite.exe"[^>]*>DevDeck-Lite.exe<\/button>/)
  assert.match(renderMarkdown('`D:\\My App\\新 (1).exe`'), />新 \(1\).exe<\/button>/)
  assert.doesNotMatch(renderMarkdown('https://example.com/a.md `go run main.go` ../secret.md\n```\nmain.go\n```'), /projectLink/)
})

test('项目链接保留可读名称并拒绝越界路径',()=>{
 const {renderMarkdown}=loadFormat()
 const html=renderMarkdown('## 完成\n**结果** [打开新版 DevDeck-Lite.exe](./build/DevDeck-Lite.exe)')
 assert.match(html,/<h2 .*完成<\/h2>/)
 assert.match(html,/<strong>结果<\/strong>/)
 assert.match(html,/data-project-file="build\/DevDeck-Lite.exe"[^>]*>打开新版 DevDeck-Lite.exe<\/button>/)
 assert.doesNotMatch(renderMarkdown('[外部](../other.exe) [脚本](javascript:alert(1))'),/projectLink|href=/)
})

test('renderAnsiLogs 忽略大小写筛选日志并从纯文本中去除 ANSI 颜色', () => {
  const { renderAnsiLogs } = loadFormat()
  const raw = 'INFO Booting\n\x1b[31mERROR\x1b[0m Port 8080 occupied\nWARN Retrying\nerror Failed'
  const result = renderAnsiLogs(raw, ' ERROR ')
  assert.equal(result.matched, 2)
  assert.equal(result.plain, 'ERROR Port 8080 occupied\nerror Failed')
})

test('renderAnsiLogs 限制渲染行数并保留完整复制文本和末行折叠', () => {
  const { renderAnsiLogs } = loadFormat()
  const result = renderAnsiLogs('first\nsecond\nthird\nthird', '', false, 2, {foldDuplicates:true})
  assert.equal(result.matched,3)
  assert.equal(result.plain,'first\nsecond\nthird')
  assert.doesNotMatch(result.html,/first/)
  assert.match(result.html,/second.*third.*×2/)
})

test('renderAnsiLogs 搜索跨颜色片段仍可定位中文文件，不把转义文本解析为标签', () => {
  const { renderAnsiLogs } = loadFormat()
  const raw = '开头\nERROR \x1b[31msrc/页\x1b[0m面.ts:42:2 <img src=x> &\n'
  const result = renderAnsiLogs(raw, '页面.ts', false, 2500, {linkFiles:true})
  assert.equal(result.total, 2)
  assert.equal(result.visible, 1)
  assert.equal(result.plain, 'ERROR src/页面.ts:42:2 <img src=x> &')
  assert.match(result.html, /data-line="2".*data-open-file="src\/页面.ts" data-open-line="42"/)
  assert.match(result.html, /ansi-red.*logHit">页.*logHit">面.ts.*&lt;img src=x&gt; &amp;/)
  assert.doesNotMatch(result.html, /<img|<script|\x1b/)
  for (const unsafe of ['../lib/main.go:9','C:\\base\\test.ts:42','https://host/a.ts:4','/tmp/test.js:3']) {
    assert.doesNotMatch(renderAnsiLogs(unsafe,'',false,2500,{linkFiles:true}).html, /data-open-file/)
  }
})

test('renderAnsiLogs 折叠保留不同端口、真实行号和被过滤行隔开的记录', () => {
  const { renderAnsiLogs } = loadFormat()
  const text = ['10:15:24 INFO :3000','10:15:25 INFO :3000','10:15:26 INFO :3001','DEBUG','10:15:27 INFO :3001'].join('\n')
  const view = renderAnsiLogs(text,'info',false,2,{foldDuplicates:true})
  assert.equal(view.matched,3)
  assert.equal(view.visible,2)
  assert.match(view.plain,/:3000\n.*:3001\n.*:3001/)
  assert.match(view.html,/data-line="3".*data-line="5"/)
  assert.doesNotMatch(view.html,/logRepeatTag/)
})

test('renderAnsiLogs 按带时区的时间戳筛选，跨午夜保留堆栈', () => {
  const {renderAnsiLogs}=loadFormat()
  const text=['2026-03-26T07:53:59Z ERROR old','at old.js:10','2026-03-26T16:00:02.135+08:00 INFO ready','at ready.js:12'].join('\n')
  const view=renderAnsiLogs(text,'',false,100,{sinceMinutes:5,nowMs:Date.parse('2026-03-26T08:02:00Z')})
  assert.equal(view.errorCount,0)
  assert.equal(view.matched,2)
  assert.match(view.plain,/INFO ready\nat ready.js/)
  const midnight=renderAnsiLogs('23:51:00 previous\n23:59:00 recent\ntrace','',false,10,{sinceMinutes:5,nowMs:new Date(2026,3,2,0,1,20).getTime()})
  assert.equal(midnight.plain, '23:59:00 recent\ntrace')
})
