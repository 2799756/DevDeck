const assert = require('node:assert/strict')
const { test } = require('node:test')
const { readFileSync } = require('node:fs')
const { Script } = require('node:vm')
const { transformSync } = require('esbuild')

// 加载纯前端 format.ts 模块用于独立单元测试。
let formatScript
function loadFormat() {
  if (!formatScript) {
    const source = readFileSync(require.resolve('./format.ts'), 'utf8')
    formatScript = new Script(transformSync(source, { loader: 'ts', format: 'cjs' }).code, { filename: 'format.ts' })
  }
  const mod = { exports: {} }
  formatScript.runInNewContext({ exports: mod.exports, module: mod })
  return mod.exports
}

test('子代理会话链接与临时工作区显示短标签', () => {
  const {renderMarkdown}=loadFormat()
  const id='12345678-abcd-4321-abcd-123456789abc'
  const dir='C:\\Users\\Test\\AppData\\Roaming\\Orvix\\chat-workspaces\\123456789'
  const html=renderMarkdown('[`'+id+'`](conversation://'+id+') `'+dir+'` '+dir+'。')
  assert.ok(html.includes('data-conversation="'+id+'"'))
  assert.equal(html.replace(/<[^>]+>/g,''),'查看过程 对话目录 对话目录。')
  assert.match(renderMarkdown('[检查目录](conversation://'+id+')'),/>检查目录<\/button>/)
  assert.doesNotMatch(renderMarkdown('[x](conversation://../other) `[x](conversation://'+id+')`'),/data-conversation/)
  assert.match(renderMarkdown('`'+dir+'\\hello.ts`'),/data-local-file=/)
})

test('流式 Markdown 跨分片与完整渲染一致，切换会话和改写正文不复用旧内容', () => {
  const { createMarkdownStream, renderMarkdown } = loadFormat()
  const stream = createMarkdownStream()
  const text = '## 结果\r\n\r\n第一段\n\n~~~go\nfunc main() {\n\n}\n~~~\n\n甲|乙\n--|--\n1|2\n\n- 一\n- 二\n\n~~~bad lang\n\n<script>安全</script>'
  for (let i=1;i<=text.length;i++) {
    const part=text.slice(0,i)
    assert.equal(stream(part,1).join(''),renderMarkdown(part,1))
  }
  for (const [body,id] of [['改写\n\n下一段',1],[text,2],['',2],[text,1]]) {
    assert.equal(stream(body,id).join(''),renderMarkdown(body,id))
  }
})

test('回复排版保留深层标题、下划线强调和表格对齐，不改写代码与标识符', () => {
  const { renderMarkdown, createMarkdownStream } = loadFormat()
  const text = '说明\n##### 补充说明\n###### 备注\n__关键值__ foo__bar__baz `__原样__`\n\n项目 | 数量 | 结果\n:--- | ---: | :---:\n正文 | **14px** | 通过'
  const html = renderMarkdown(text,1)
  assert.match(html, /<h5 class="mdH5">补充说明<\/h5><h6 class="mdH6">备注<\/h6>/)
  assert.match(html, /<strong>关键值<\/strong><span class="mdGap"> <\/span>foo__bar__baz <code class="inlineCode">__原样__<\/code>/)
  assert.match(html, /<th class="mdRight">数量<\/th><th class="mdCenter">结果/)
  assert.match(html, /<td class="mdRight"><strong>14px<\/strong><\/td><td class="mdCenter">.*通过/)
  assert.match(renderMarkdown('99. 甲\n100. 乙'), /start="99" style="--marker-width:4.5ch"/)
  const stream=createMarkdownStream()
  for(let i=1;i<=text.length;i++)assert.equal(stream(text.slice(0,i),1).join(''),renderMarkdown(text.slice(0,i),1))
})

test('回复只按 Markdown 标记渲染标题、加粗和代码，普通文字不自动强调',()=>{
  const {renderMarkdown,createMarkdownStream}=loadFormat()
  const source='这是 NodeSeek 上的转让帖，总价 166 元。\n\n产品与价格\n\n- 商家：示例，到期日 2027-11-27。\n\n风险与口碑\n\n- 请先核实配置，再确认续费价格。'
  assert.doesNotMatch(renderMarkdown(source),/<strong>|<h[1-6]|<code|data-section/)
  const rich='### 产品与价格\n\n- **商家**：示例\n- 价格：**166 元**'
  assert.match(renderMarkdown(rich),/<h3 class="mdH3">产品与价格<\/h3>.*<strong>商家<\/strong>：示例.*价格：<strong>166<span class="mdGap"> <\/span>元<\/strong>/)
  for(const text of [source,rich]){
    const stream=createMarkdownStream()
    for(let i=1;i<=text.length;i++)assert.equal(stream(text.slice(0,i),1).join(''),renderMarkdown(text.slice(0,i),1))
  }
})

test('回复统一中英文与数字的间距，保留原文空格和技术内容',()=>{
  const {renderMarkdown,createMarkdownStream}=loadFormat()
  const source='送出 **100 个**，送出**100个**，支持HK7线路，是 **国际线路**。'
  const html=renderMarkdown(source)
  const gap='<span class="mdGap"></span>'
  const space='<span class="mdGap"> </span>'
  assert.ok(html.includes(`出${space}<strong>100${space}个</strong>，送出${gap}<strong>100${gap}个</strong>，支持${gap}HK7${gap}线路`))
  assert.ok(html.includes('是<span class="mdJoin"> </span><strong>国际线路</strong>'))
  assert.equal(html.replace(/<[^>]*>/g,''),source.replaceAll('**',''))
  assert.doesNotMatch(renderMarkdown('Hello world，中文 词组，`文件1.txt` [文档2](https://example.org/a1)\n\n~~~\n输出100个\n~~~'),/mdGap|mdJoin/)
  const stream=createMarkdownStream()
  for(let i=1;i<=source.length;i++)assert.equal(stream(source.slice(0,i),1).join(''),renderMarkdown(source.slice(0,i)))
})

test('回复合并普通软换行，保留显式换行和代码原文',()=>{
  const {renderMarkdown}=loadFormat()
  assert.match(renderMarkdown('first\nsecond  \nthird\\\nlast'),/first second<br>third<br>last/)
  assert.match(renderMarkdown('> first\n> second'),/first second/)
  assert.match(renderMarkdown('~~~\nfirst\nsecond\n~~~'),/first\nsecond/)
})

test('有序列表保留分段编号，缩进说明与代码留在所属步骤，流式和完整渲染一致', () => {
  const { createMarkdownStream, renderMarkdown } = loadFormat()
  const stream = createMarkdownStream()
  const text = '1. 修改文件\n\n   - 补充说明\n\n2. 检查\n   ~~~ts\n   if (ok) {\n     run()\n   }\n   ~~~\n\n   保留原函数\n\n3. 样式\n\n普通段落\n\n4. 测试'
  for (let i=1;i<=text.length;i++) {
    const part = text.slice(0,i)
    assert.equal(stream(part,1).join(''),renderMarkdown(part,1))
  }
  const html = renderMarkdown(text)
  assert.match(html, /修改文件<ul class="mdList"><li>补充说明<\/li><\/ul><\/li><li>检查<div class="codeBlock">/)
  assert.match(html, /\n  run\(\)\n}/)
  assert.match(html, /<p class="mdP">保留原函数<\/p><\/li><li>样式<\/li><\/ol>/)
  assert.match(html, /<ol class="mdList" start="4"><li>测试/)
  assert.match(renderMarkdown('2. 命令\n   ~~~powershell\n   Get-Date\n   ~~~', 7, true), /data-shell="powershell" data-session="7"/)
})

test('Markdown 长回答保留多级列表、任务归属和代码围栏', () => {
  const {renderMarkdown, createMarkdownStream} = loadFormat()
  const source = '- **任务进度**\n  - 子项\n    1. 操作\n  - [x] 完成\n    - [ ] 待办\n\n- **验证**\n  ~~~bash\n  echo ok\n  ~~~\n\n正文'
  const html = renderMarkdown(source)
  assert.match(html, /任务进度<\/strong><ul class="mdList"><li>子项<ol class="mdList"><li>操作/)
  assert.match(html, /mdTaskLabel">完成<\/span><ul class="mdList"><li class="mdTask /)
  assert.match(html, /验证<\/strong><div class="codeBlock">.*<\/li><\/ul><p class="mdP">正文/s)
  const stream = createMarkdownStream()
  for (let i=1; i<=source.length; i++) assert.equal(stream(source.slice(0,i),1).join(''), renderMarkdown(source.slice(0,i)))
})

test('Markdown 区分快捷键、尺寸、选项和源码，表格中的竖线保留在原列', () => {
  const {renderMarkdown} = loadFormat()
  const html = renderMarkdown('`搜索设置 Ctrl+F` `13px–14px` `Low / Med / High` `.taskProgress` `npm test`\n自动验证：单测（18/18）通过')
  assert.match(html, /搜索设置 <kbd class="kbd">Ctrl\+F/)
  assert.match(html, /mdMeasure">13px–14px.*mdLabel">Low \/ Med \/ High.*mdSnippet">\.taskProgress.*inlineCode">npm test/)
  assert.match(html, /mdPositive">（18\/18）/)
  assert.doesNotMatch(renderMarkdown('进度（3/3）\n用例（2/3）\n`echo Ctrl+F && npm test`'), /mdPositive|<kbd/)
  const table = renderMarkdown('用例 | 说明\n---|---\n`TestA|TestB` | 甲\\|乙')
  assert.match(table, /TestA\|TestB<\/code><\/td><td>甲\|乙<\/td>/)
})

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
  assert.match(html, /class="mdP mdGallery"/)
  assert.match(renderMarkdown('说明 ![图](a.png) ![图](b.png)'), /^<p class="mdP">说明 .*<\/p><p class="mdP mdGallery">/)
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
  const html = renderMarkdown('已写入 AGENTS.md，查看 `workbench/chat.ts`。打开 D:\\Orvix\\build\\run\\Orvix.exe。')
  assert.match(html, /data-project-file="AGENTS.md"[^>]*>AGENTS.md<\/button>/)
  assert.match(html, /data-project-file="workbench\/chat.ts"/)
  assert.match(html, /data-local-file="D:\/Orvix\/build\/run\/Orvix.exe"[^>]*>Orvix.exe<\/button>/)
  assert.match(renderMarkdown('`D:\\My App\\新 (1).exe`'), />新 \(1\).exe<\/button>/)
  assert.doesNotMatch(renderMarkdown('https://example.com/a.md `go run main.go` ../secret.md\n```\nmain.go\n```'), /projectLink/)
})

test('Markdown 文件定位行与路径分开，支持 Windows、行区间和自定义链接名',()=>{
  const {renderMarkdown}=loadFormat()
  for(const source of ['src/中文.ts:42:3','[查看](src/中文.ts#L42-L54)','[定位](file:///D:/src/中文.ts#L42C3)','D:\\src\\中文.ts:42-54']){
    const html=renderMarkdown(source)
    assert.match(html,/data-file-line="42"/)
    assert.match(html,/data-(?:local|project)-file="(?:D:\/)?src\/中文\.ts"/)
  }
  assert.doesNotMatch(renderMarkdown('src/中文.ts'),/data-file-line/)
})

test('聊天正文和行内代码识别行列号，打开与复制只使用文件路径',()=>{
  const {renderMarkdown}=loadFormat()
  for (const path of ['D:/src/a.ts:42:3','/D:/src/a.ts:42','file:///D:/src/a.ts#L607-L614','D:\\src\\a.ts:42-51']) {
    for (const ref of [path, '`'+path+'`']) {
      const html=renderMarkdown('查看 '+ref+'。')
      assert.match(html,/data-local-file="D:\/src\/a.ts"/)
      assert.ok(html.includes('title="D:\\src\\a.ts"'))
      assert.ok(html.includes('>a.ts'+path.split('a.ts')[1]+'</button>'))
    }
  }
  assert.match(renderMarkdown('src/a.ts#L42'),/data-project-file="src\/a.ts"[^>]*>src\/a.ts#L42</)
  assert.match(renderMarkdown('[`a.ts`](file:///D:/src/a.ts#L42)'),/data-local-file="D:\/src\/a.ts"[^>]*>a.ts</)
  assert.doesNotMatch(renderMarkdown('https://example.com/a.ts:42 ../a.ts:2 file://server/share/a.ts#L1 src/a.ts:0'),/projectLink/)
})

test('项目链接保留可读名称并拒绝越界路径',()=>{
 const {renderMarkdown}=loadFormat()
 const html=renderMarkdown('## 完成\n**结果** [打开新版 Orvix.exe](./build/Orvix.exe)')
 assert.match(html,/<h2 .*完成<\/h2>/)
 assert.match(html,/<strong>结果<\/strong>/)
 assert.match(html,/data-project-file="build\/Orvix.exe"[^>]*>打开新版 Orvix.exe<\/button>/)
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

test('renderAnsiLogs 支持 256/真彩色 ANSI、背景色、斜体下划线与跨行状态延续', () => {
  const { renderAnsiLogs } = loadFormat()
  const raw = '\x1b[38;5;208;48;2;10;20;30;3;4m橙字背景\n延续第二行\x1b[0m普通'
  const view = renderAnsiLogs(raw)
  assert.match(view.html, /color:#ff8700/)
  assert.match(view.html, /background-color:rgb\(10,20,30\)/)
  assert.match(view.html, /ansi-italic/)
  assert.match(view.html, /ansi-underline/)
  assert.match(view.html, /data-line="2"><span class="ansi-italic ansi-underline" style="color:#ff8700;background-color:rgb\(10,20,30\)">延续第二行<\/span>普通/)

  // xterm 256 色 0–15 映射到主题适配 CSS 类，不输出硬编码 hex。
  const std256 = renderAnsiLogs('\x1b[38;5;0m黑\x1b[38;5;15;48;5;9m亮白红底\x1b[0m\x1b[48;5;2m绿底\x1b[0m')
  assert.match(std256.html, /<span class="ansi-black">黑<\/span>/)
  assert.match(std256.html, /<span class="ansi-bright-white ansi-bg-bright-red">亮白红底<\/span>/)
  assert.match(std256.html, /<span class="ansi-bg-green">绿底<\/span>/)
  assert.doesNotMatch(std256.html, /#1f2328|#f0f6fc|style="color:#/)
})

test('renderAnsiLogs 过滤误报并让错误堆栈续行随仅看错误保留', () => {
  const { renderAnsiLogs } = loadFormat()
  const raw = [
    'INFO compiled with 0 errors, 0 warnings',
    'INFO loaded ErrorBoundary.tsx (error_count=0)',
    'GET /api/error-codes HTTP/1.1 200',
    'java.lang.NullPointerException: boom',
    '    at com.demo.App.main(App.java:42)',
    'Caused by: java.io.IOException: disk full',
    'INFO recovered',
  ].join('\n')
  const all = renderAnsiLogs(raw)
  assert.equal(all.errorCount, 1)
  assert.equal(all.warnCount, 0)
  const errOnly = renderAnsiLogs(raw, '', true)
  assert.equal(errOnly.matched, 3)
  assert.match(errOnly.plain, /NullPointerException/)
  assert.match(errOnly.plain, /App\.java:42/)
  assert.match(errOnly.plain, /Caused by:/)
  assert.doesNotMatch(errOnly.plain, /ErrorBoundary|0 errors|recovered/)
})

test('renderAnsiLogs 支持正则、大小写、排除词、查找模式、项目绝对路径、TS 行列和本机链接', () => {
  const { renderAnsiLogs, parseJsonLogLine } = loadFormat()
  const raw = [
    'INFO healthcheck ok',
    'INFO Ready at http://localhost:5173/app',
    'ERROR src/main.ts(18,5) failed',
    'ERROR D:\\work\\demo\\src\\api.go:99 timeout',
    'ERROR C:\\outside\\secret.go:12 leak',
  ].join('\n')
  const excl = renderAnsiLogs(raw, '-healthcheck', false, 100, { linkFiles: true, projectDir: 'D:\\work\\demo' })
  assert.doesNotMatch(excl.plain, /healthcheck/)
  assert.match(excl.html, /data-open-url="http:\/\/localhost:5173\/app"/)
  assert.match(excl.html, /data-open-file="src\/main\.ts" data-open-line="18"/)
  assert.match(excl.html, /data-open-file="src\/api\.go" data-open-line="99"/)
  assert.doesNotMatch(excl.html, /data-open-file="[^"]*secret\.go/)

  const findOnly = renderAnsiLogs(raw, 'timeout', false, 100, { filterMode: 'find' })
  assert.equal(findOnly.matched, 5)
  assert.match(findOnly.html, /<mark class="logHit">timeout<\/mark>/)

  const badRe = renderAnsiLogs(raw, '[unclosed', false, 100, { regex: true })
  assert.ok(badRe.regexError)

  const parsed = parseJsonLogLine('{"level":"error","time":"2026-12-19T10:00:00Z","msg":"db failed","code":500}')
  assert.ok(parsed)
  assert.equal(parsed.level, 'err')
  assert.equal(parsed.msg, 'db failed')
  assert.equal(parsed.fields[0].key, 'code')
})

test('聊天摘要识别统计、状态与网址，保留命令和代码块原文', () => {
  const {renderMarkdown, createMarkdownStream} = loadFormat()
  const body = '**测试通过**\n\n- **错误：** 请求超时\n- 注意：请检查配置\n- `110 files changed, 5818 insertions(+), 1941 deletions(-)`\n- **提交：** `82e1818`\n\n远程仓库：`https://github.com/demo/app.git`'
  const html = renderMarkdown(body)
  assert.match(html, /mdPositive"><svg[^]*?<\/svg>测试通过/)
  assert.match(html, /mdNegative"><svg[^]*?<\/svg>错误/)
  assert.match(html, /mdCaution"><svg[^]*?<\/svg>注意/)
  assert.match(html, /110 个文件.*\+5,818.*−1,941/)
  assert.match(html, /href="https:\/\/github.com\/demo\/app\/commit\/82e1818"/)
  assert.doesNotMatch(renderMarkdown(body+'\nhttps://github.com/demo/other'), /\/commit\//)
  assert.match(renderMarkdown('1 file changed, 1 deletion(-)'), /1 个文件.*−1/)
  assert.match(renderMarkdown('文档：https://example.org/a.ts?a=1&b=2。'), /href="https:\/\/example.org\/a.ts\?a=1&amp;b=2".*<\/a>。/)
  assert.match(renderMarkdown('[`文档`](https://example.org)'), />文档<\/a>/)
  assert.doesNotMatch(renderMarkdown('失败时重试\n`curl https://example.org`\n~~~text\n错误：1 file changed\nhttps://example.org\n~~~'), /mdNegative|mdStats|href=/)
  const stream = createMarkdownStream()
  for (let i=1; i<=body.length; i++) assert.equal(stream(body.slice(0,i),1).join(''), renderMarkdown(body.slice(0,i)))
})

test('聊天通用摘要支持分支、提交、文件、版本、服务和测试，流式结果一致', () => {
  const {renderMarkdown, createMarkdownStream} = loadFormat()
  const body = [
    '**已全部暂存完成：**',
    '- **分支：** `feat/demo`（跟踪 `origin/feat/demo`）',
    '- **提交：** `feat(ui): 更新列表`（含 2 个文件）',
    '- **测试：** 16 项通过，0 失败，2 跳过',
    '- **构建：** 成功',
    '- **修改文件：** `src/main.ts:42`',
    '- 版本：v1.2.3',
    '- 服务地址：`localhost:8080`',
    '- 端口：8080',
  ].join('\n')
  const html = renderMarkdown(body)
  assert.match(html, /title="feat\/demo → origin\/feat\/demo".*?<\/svg>feat\/demo<\/span>/)
  assert.match(html, /mdKind">feat\(ui\)<\/span> 更新列表.*mdAside">（含 2 个文件）/)
  assert.match(html, /mdPositive">16 项通过.*mdAside">0 失败.*mdCaution">2 跳过/)
  assert.match(html, /构建：<\/strong> <span class="mdPositive">.*?<\/svg>成功/)
  assert.match(html, /data-project-file="src\/main.ts"/)
  assert.match(html, /<\/svg>v1.2.3.*<\/svg>localhost:8080.*<\/svg>8080/)
  assert.match(renderMarkdown('分支：`dev`（跟踪 `origin/main`）'), /<\/svg>dev → origin\/main/)
  assert.doesNotMatch(renderMarkdown('构建失败时重试\n端口：65536\n`npm install app@1.2.3`\n~~~text\n测试：1 通过\n~~~'), /mdSymbol|mdPositive|mdKind/)
  assert.doesNotMatch(renderMarkdown('`fix: <img src=x>`'), /<img/)
  const stream = createMarkdownStream()
  for (let i=1; i<=body.length; i++) assert.equal(stream(body.slice(0,i),1).join(''), renderMarkdown(body.slice(0,i)))
})

test('聊天长文件清单可展开，单工作树摘要保留原文，异常说明不折叠', () => {
  const {renderMarkdown, createMarkdownStream} = loadFormat()
  const files = ['main.go','agent.go','read.go','relay.go','workbench/chat.ts'].map(f => '`'+f+'`').join('、')
  const body = '- **工作树列表：** 仅 `D:/Orvix ff222d1 [feat/demo]`（无其他工作树）\n- 当前改动：98 个文件（`+4144 / -1941`）\n  - 未跟踪文件：'+files
  const html = renderMarkdown(body)
  assert.match(html, /工作树（1） · ff222d1<\/summary>.*D:\/Orvix ff222d1 \[feat\/demo\]/)
  assert.match(html, /mdPositive">\+4,144.*mdNegative">−1,941/)
  assert.match(html, /<summary>未跟踪文件（5）<\/summary>/)
  assert.equal((html.match(/data-project-file=/g)||[]).length,5)
  assert.doesNotMatch(renderMarkdown('未跟踪文件：'+files+'，注意配置冲突'), /<details/)
  assert.doesNotMatch(renderMarkdown('文件：`a.go`、`b.go`\n\n~~~\n'+files+'\n~~~'), /<details/)
  const stream = createMarkdownStream()
  for(let i=1;i<=body.length;i++) assert.equal(stream(body.slice(0,i),1).join(''),renderMarkdown(body.slice(0,i),1))
})

test('聊天仓库链接简写名称，保留克隆地址、指定标题和深层链接', () => {
  const {renderMarkdown} = loadFormat()
  const url = 'https://github.com/2799756/Orvix.git'
  for (const value of [url, '`'+url+'`', '['+url+']('+url+')']) {
    const html = renderMarkdown('远程仓库：'+value)
    assert.ok(html.includes('href="https://github.com/2799756/Orvix" title="'+url+'"'))
    assert.match(html, /<svg class="githubMark".*<\/svg>2799756\/Orvix<\/a>/)
  }
  assert.match(renderMarkdown('[查看项目]('+url+')'), />查看项目<\/a>/)
  assert.match(renderMarkdown('https://gitlab.com/team/project.name/'), />team\/project.name<\/a>/)
  assert.doesNotMatch(renderMarkdown('https://gitlab.com/team/project.name/'), /githubMark/)
  for (const path of ['https://github.com/demo/app/blob/main/a.ts', 'https://example.org/demo/app.git', 'https://github.com/demo/app?q=1']) {
    assert.ok(renderMarkdown(path).includes('>'+path+'</a>'))
  }
})

test('聊天推送摘要合并同名分支，异名保留方向，仓库明确后链接比较页', () => {
  const {renderMarkdown, createMarkdownStream} = loadFormat()
  const push = '- **推送：** `ff222d1..82e1818 feat/demo → origin/feat/demo`'
  const html = renderMarkdown(push)
  assert.match(html, /mdRange">ff222d1\.\.82e1818<\/span> <span class="mdTarget">→ origin\/feat\/demo/)
  assert.doesNotMatch(html, /href=|inlineCode/)
  assert.match(renderMarkdown('`ff222d1..82e1818 dev -> origin/main`'), /<span>dev<\/span> .*→ origin\/main/)
  const stream = createMarkdownStream()
  stream(push + '\n\n', 1)
  const body = push + '\n\n远程仓库：https://github.com/demo/app.git'
  assert.equal(stream(body, 1).join(''), renderMarkdown(body))
  assert.match(renderMarkdown(body), /href="https:\/\/github.com\/demo\/app\/compare\/ff222d1\.\.82e1818"/)
  assert.doesNotMatch(renderMarkdown('~~~\n' + push + '\n~~~\n`git push origin main`'), /mdPush/)
})
test('图片链接保留文件入口，整条回复和流式更新按路径去重', () => {
  const { renderMarkdown, createMarkdownStream } = loadFormat()
  const first = '已保存 [drawing.svg](./drawing.svg)（800×600）。\n\n'
  const source = first + '- 查看 [原图](DRAWING.SVG)\n- ![图](a.png)\n- [另一个](a.png)'
  const stream = createMarkdownStream()
  stream(first + '- 查看', 7)
  const html = renderMarkdown(source, 7)
  assert.equal(stream(source, 7).join(''), html)
  assert.equal((html.match(/<img /g) || []).length, 2)
  assert.match(html, /drawing.svg<\/button>（800×600）。<\/p>.*path=drawing.svg/)
  assert.match(html, /data-project-file="DRAWING.SVG"[^>]*>原图/)
  assert.match(renderMarkdown('[图](file:///C:/Temp/test.svg)', 7), /path=C%3A%2FTemp%2Ftest.svg/)
  assert.doesNotMatch(renderMarkdown('drawing.svg `drawing.svg` [源码](drawing.svg:2) [外部](https://example.com/a.svg)', 7), /<img/)
})
