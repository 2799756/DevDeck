const { readFileSync } = require('node:fs')
const { join } = require('node:path')

// 构建和模板测试共用片段展开规则，限制为工作台目录内的 HTML 文件。
function template(name = 'panel.html', parents = []) {
  if (parents.includes(name)) throw new Error('模板循环引用 ' + name)
  return readFileSync(join(__dirname, name), 'utf8')
    .replace(/<!--\s*(?:shared-composer|include:([\w.-]+\.html))\s*-->/g,
      (_, file) => template(file || 'composer.html', [...parents, name]))
}
module.exports = template
