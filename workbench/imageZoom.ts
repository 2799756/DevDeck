import {ref} from 'vue'

// 草稿画布和消息预览共用视口缩放，图片本身及标注坐标不变。
export function createImageZoom(element:()=>HTMLElement|null){
  const scale=ref(1),x=ref(0),y=ref(0)
  function reset(){scale.value=1;x.value=y.value=0}
  function zoom(direction:number,e?:WheelEvent){
    const image=element()
    if(!image?.parentElement||!direction)return
    const r=image.parentElement.getBoundingClientRect()
    const dx=e?e.clientX-r.left-r.width/2:0,dy=e?e.clientY-r.top-r.height/2:0
    const old=scale.value
    scale.value=Math.max(.25,Math.min(8,old*(direction>0?1.25:.8)))
    // 以光标为中心缩放，恢复初始大小时自动居中。
    function offset(size:number,anchor:number,current:number){
      const limit=Math.max(0,size*(scale.value-1)/2)
      return Math.max(-limit,Math.min(limit,anchor+(current-anchor)*scale.value/old))
    }
    x.value=offset(image.offsetWidth,dx,x.value)
    y.value=offset(image.offsetHeight,dy,y.value)
  }
  return {scale,x,y,reset,zoom}
}
