const fs = require('node:fs')
const { buildSync } = require('esbuild')
const { compile } = require('@vue/compiler-dom')
const template = require('./template.cjs')()
const { code } = compile(template, { mode: 'module', hoistStatic: true })
const source = fs.readFileSync('panel.ts', 'utf8')
buildSync({
  stdin: { contents: "import './styles/index.css'\n" + code + '\n' + source, resolveDir: process.cwd(), loader: 'ts' },
  bundle: true, minify: true, outfile: 'assets/ui.js', external: ['/wallpaper.jpg'], target: 'es2022',
  nodePaths: [require('node:path').dirname(require.resolve('vue/package.json')) + '/..'],
  define: {
    'process.env.NODE_ENV': '"production"', __VUE_OPTIONS_API__: 'false',
    __VUE_PROD_DEVTOOLS__: 'false', __VUE_PROD_HYDRATION_MISMATCH_DETAILS__: 'false'
  }, format: 'iife', legalComments: 'inline'
})

// 保留独立解码模块，仅在上传 HEIC / HEIF 时加载。
fs.copyFileSync(require.resolve('heic-to/csp'), 'assets/heic.js')
