const lang = document.querySelector('#lang')
const copy = document.querySelector('#copy')
const guide = document.querySelector('#guide')
const preview = document.querySelector('.preview img')
const original = { title: document.title, guide: guide.href, alt: preview.alt }
const labels = [...document.querySelectorAll('[data-zh]')].map(el => [el, el.textContent])
let zh, timer

// 首次访问跟随浏览器语言，之后使用手动选择。
function render(chinese) {
  zh = chinese
  clearTimeout(timer)
  document.documentElement.lang = zh ? 'zh-CN' : 'en'
  document.title = zh ? 'Orvix — Windows 多 Agent 本地开发工作台' : original.title
  for (const [el, english] of labels) el.textContent = zh ? el.dataset.zh : english
  lang.querySelector('span').textContent = zh ? 'English' : '中文'
  guide.href = zh ? 'https://github.com/2799756/Orvix/blob/main/README.zh-CN.md' : original.guide
  preview.alt = zh ? 'Orvix 工作台中的两个示例项目与 Agent 会话' : original.alt
}
let preference
try { preference = localStorage.getItem('orvix-language') } catch {}
render((preference || navigator.language).startsWith('zh'))
lang.onclick = () => {
  render(!zh)
  try { localStorage.setItem('orvix-language', document.documentElement.lang) } catch {}
}
copy.onclick = async () => {
  const code = document.querySelector('code')
  try {
    await navigator.clipboard.writeText(code.innerText)
    copy.textContent = zh ? '已复制' : 'Copied'
  } catch {
    window.getSelection().selectAllChildren(code)
    copy.textContent = zh ? '已选中' : 'Selected'
  }
  clearTimeout(timer)
  timer = setTimeout(() => { copy.textContent = zh ? '复制' : 'Copy' }, 1800)
}