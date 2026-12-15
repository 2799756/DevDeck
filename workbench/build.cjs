const fs = require('node:fs')
const { buildSync } = require('esbuild')
const { compile } = require('@vue/compiler-dom')
const template = fs.readFileSync('panel.html', 'utf8').replaceAll('<!-- shared-composer -->', () => fs.readFileSync('composer.html', 'utf8'))
const { code } = compile(template, { mode: 'module', hoistStatic: true })
const source = fs.readFileSync('panel.ts', 'utf8')
const result = buildSync({
  stdin: { contents: code + '\n' + source, resolveDir: process.cwd(), loader: 'ts' },
  bundle: true, minify: true, write: false, target: 'es2022',
  nodePaths: [require('node:path').dirname(require.resolve('vue/package.json')) + '/..'],
  define: {
    'process.env.NODE_ENV': '"production"', __VUE_OPTIONS_API__: 'false',
    __VUE_PROD_DEVTOOLS__: 'false', __VUE_PROD_HYDRATION_MISMATCH_DETAILS__: 'false'
  }, format: 'iife', legalComments: 'inline'
})
fs.writeFileSync('assets/ui.js', result.outputFiles[0].text.replace(/<\/script/gi, '<\\/script'))
