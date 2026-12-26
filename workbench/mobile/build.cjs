const fs = require('node:fs')
const path = require('node:path')
const {buildSync} = require('esbuild')
const {compile} = require('@vue/compiler-dom')
const read = file => fs.readFileSync(path.join(__dirname,file),'utf8').replace(/^\uFEFF/,'')
const {code} = compile(read('view.html'), {mode:'module',hoistStatic:true})
function bundle(demo) {
  const result = buildSync({
    stdin:{contents:code+'\n'+read('app.ts'),resolveDir:__dirname,loader:'ts'},
    bundle:true,minify:true,write:false,target:'es2022',format:'iife',
    define:{__DEMO__:String(demo),'process.env.NODE_ENV':'"production"',__VUE_OPTIONS_API__:'false',
      __VUE_PROD_DEVTOOLS__:'false',__VUE_PROD_HYDRATION_MISMATCH_DETAILS__:'false'}
  })
  return result.outputFiles[0].text
}
const css=read('view.css').replace('horizon.svg','data:image/svg+xml;base64,'+Buffer.from(read('horizon.svg')).toString('base64'))
const html=read('index.html')
if (process.argv.includes('--demo')) {
  const dir=path.join(__dirname,'../../build')
  fs.mkdirSync(dir,{recursive:true})
  fs.writeFileSync(path.join(dir,'Orvix-Mobile.html'),html.replace(/<link rel="(?:manifest|apple-touch-icon)"[^>]*>/g,'')
    .replace('<link rel="stylesheet" href="/mobile.css">',()=>'<style>'+css+'</style>')
    .replace('<script src="/mobile.js"></script>',()=>'<script>'+bundle(true).replace(/<\/script/gi,'<\\/script')+'</script>'))
} else {
  const js=bundle(false)
  const version=require('node:crypto').createHash('sha256').update(js+html+css).digest('hex').slice(0,16)
  for(const file of ['mobile-icon.png','manifest.webmanifest'])
    fs.copyFileSync(path.join(__dirname,file),path.join(__dirname,'../assets',file))
  fs.writeFileSync(path.join(__dirname,'../assets/mobile-sw.js'),read('mobile-sw.js').replace('__VERSION__',version))
  for(const [ext,data] of Object.entries({js,css,html}))
    fs.writeFileSync(path.join(__dirname,'../assets/mobile.'+ext),data)
}
