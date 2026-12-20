const { readFileSync } = require('node:fs')
const { join } = require('node:path')

// 构建与测试共用片段展开和下拉框挂载逻辑，仅处理工作台内的 HTML 文件。
function template(name = 'panel.html', parents = []) {
  if (parents.includes(name)) throw new Error('模板循环引用 ' + name)
  return readFileSync(join(__dirname, name), 'utf8')
    .replace(/<select\b/g, '<select @vue:before-mount="mountSelectLabel($event.el)"')
    .replace(/<!--\s*(?:shared-composer|include:([\w.-]+\.html))\s*-->/g,
      (_, file) => template(file || 'composer.html', [...parents, name]))
}
module.exports = template
