const cacheName='orvix-mobile-__VERSION__'
const assets=['/mobile.css','/mobile.js','/mobile-icon.png','/manifest.webmanifest']
self.addEventListener('install',event=>event.waitUntil(caches.open(cacheName).then(cache=>cache.addAll(assets))))
self.addEventListener('activate',event=>event.waitUntil((async()=>{
  for(const key of await caches.keys())if(key.startsWith('orvix-mobile-')&&key!==cacheName)await caches.delete(key)
  await self.clients.claim()
})()))
self.addEventListener('fetch',event=>{
  const url=new URL(event.request.url)
  if(url.origin!==self.location.origin||event.request.method!=='GET'||!assets.includes(url.pathname)||url.search)return
  event.respondWith(fetch(event.request).catch(async()=>await (await caches.open(cacheName)).match(event.request)||Response.error()))
})
self.addEventListener('push',event=>{
  let status=''
  try{status=event.data?.json()?.status}catch{}
  const body=['待回复','已完成','失败'].includes(status)?'有任务'+status:'任务状态已更新'
  event.waitUntil(self.registration.showNotification('Orvix',{body,icon:'/mobile-icon.png',tag:'orvix-update'}))
})
self.addEventListener('notificationclick',event=>{
  event.notification.close()
  event.waitUntil((async()=>{
    const [windowClient]=await self.clients.matchAll({type:'window'})
    if(windowClient)return windowClient.focus()
    return self.clients.openWindow('/')
  })())
})
