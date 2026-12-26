const fs = require('node:fs')
const { buildSync } = require('esbuild')
const { compile } = require('@vue/compiler-dom')
const expand = require('./template.cjs')
require('./mobile/build.cjs')
const template = expand()
// 主屏和副屏共用同一份消息流与输入栏模板，分别绑定各自的 Vue 实例。
const body=template.split('<!-- chat-body-start -->')[1].split('<!-- chat-body-end -->')[0]
const pane=compile('<div v-if="active && draft" class="chatMain deskBody" :data-pane="paneID">'+body+expand('desk_dialog.html')+'</div>',{mode:'function',prefixIdentifiers:true,hoistStatic:true})

const { code } = compile(template, { mode: 'module', hoistStatic: true })
const source = fs.readFileSync('panel.ts', 'utf8')
buildSync({
  stdin: { contents: "import './styles/index.css'\n" + code + "\nimport * as VueRuntime from 'vue'\nconst renderPane=((Vue)=>{"+pane.code+"})(VueRuntime)\n" + source, resolveDir: process.cwd(), loader: 'ts' },
  bundle: true, minify: true, outfile: 'assets/ui.js', external: ['/wallpaper.jpg'], target: 'es2022',
  loader: { '.woff2': 'dataurl' },
  banner: { css: '/*!\n' + fs.readFileSync(require.resolve('@fontsource-variable/inter/LICENSE'), 'utf8') + '\n*/' },
  nodePaths: [require('node:path').dirname(require.resolve('vue/package.json')) + '/..'],
  define: {
    'process.env.NODE_ENV': '"production"', __VUE_OPTIONS_API__: 'false',
    __VUE_PROD_DEVTOOLS__: 'false', __VUE_PROD_HYDRATION_MISMATCH_DETAILS__: 'false'
  }, format: 'iife', legalComments: 'inline'
})

// 保留独立解码模块，仅在上传 HEIC / HEIF 时加载。
fs.copyFileSync(require.resolve('heic-to/csp'), 'assets/heic.js')
