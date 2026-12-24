// 为全站分段控件驱动滑动胶囊指示块，兼容变宽标签、折行与跨视图切换。

const SEGMENT_SELECTOR = '.segTabs, .usageSwitch, .workspaceSwitch, .serviceFilters, .dockModeSwitch, .browserLogsTabs'

type ThumbRect = { x: number; y: number; w: number; h: number }

// 将测量结果写入 CSS 变量，供 ::before 伪元素绘制滑动胶囊。
function applyRect(el: HTMLElement, rect: ThumbRect) {
  el.style.setProperty('--thumb-x', `${rect.x}px`)
  el.style.setProperty('--thumb-y', `${rect.y}px`)
  el.style.setProperty('--thumb-w', `${rect.w}px`)
  el.style.setProperty('--thumb-h', `${rect.h}px`)
}

// 比较两个矩形是否一致，避免重复触发样式写入。
function sameRect(a: ThumbRect | undefined, b: ThumbRect): boolean {
  return !!a && a.x === b.x && a.y === b.y && a.w === b.w && a.h === b.h
}

// 查找分段容器内当前激活按钮。
function activeSegmentButton(container: HTMLElement): HTMLElement | null {
  for (const child of Array.from(container.children)) {
    if (!(child instanceof HTMLElement) || child.tagName !== 'BUTTON') continue
    if (
      child.getAttribute('aria-pressed') === 'true' ||
      child.getAttribute('aria-selected') === 'true' ||
      child.classList.contains('active')
    ) {
      return child
    }
  }
  return null
}

// 监听 DOM 与尺寸变化，无轮询维护全站分段控件的滑动胶囊位置。
export function mountSegmentThumbs(root: ParentNode | null = typeof document !== 'undefined' ? document.body : null): () => void {
  if (!root || typeof window === 'undefined' || typeof MutationObserver === 'undefined') {
    return () => {}
  }
  const containerRoot = root

  const lastRects = new WeakMap<HTMLElement, ThumbRect>()
  const observed = new WeakSet<HTMLElement>()
  // 记录顶栏工作面切换的上一次胶囊位置，切页重建节点时可无缝滑到新标签。
  let lastWorkspaceRect: ThumbRect | undefined
  let rafId = 0
  const promoteIds = new Set<number>()

  const resizeObserver = typeof ResizeObserver !== 'undefined'
    ? new ResizeObserver(() => schedule())
    : null

  // 同步单个分段容器的胶囊尺寸与坐标。
  function syncOne(container: HTMLElement) {
    if (resizeObserver && !observed.has(container)) {
      observed.add(container)
      resizeObserver.observe(container)
    }
    const active = activeSegmentButton(container)
    if (!active || active.offsetWidth <= 0 || active.offsetHeight <= 0) {
      delete container.dataset.thumb
      lastRects.delete(container)
      return
    }
    const next: ThumbRect = {
      x: active.offsetLeft,
      y: active.offsetTop,
      w: active.offsetWidth,
      h: active.offsetHeight,
    }
    const isWorkspace = container.classList.contains('workspaceSwitch')
    const prev = lastRects.get(container)

    if (!container.dataset.thumb) {
      // 顶栏工作面切换因 v-if 重建节点时，先落在上一页位置，下一帧滑向目标标签。
      if (isWorkspace && lastWorkspaceRect && Math.abs(lastWorkspaceRect.x - next.x) > 1) {
        container.dataset.thumb = 'init'
        applyRect(container, lastWorkspaceRect)
        void container.offsetWidth
        container.dataset.thumb = 'ready'
        applyRect(container, next)
        lastRects.set(container, next)
        lastWorkspaceRect = next
        return
      }
      container.dataset.thumb = 'init'
      applyRect(container, next)
      lastRects.set(container, next)
      if (isWorkspace) lastWorkspaceRect = next
      const id = window.requestAnimationFrame(() => {
        promoteIds.delete(id)
        if (container.isConnected && container.dataset.thumb === 'init') {
          container.dataset.thumb = 'ready'
        }
      })
      promoteIds.add(id)
      return
    }

    if (!sameRect(prev, next)) {
      applyRect(container, next)
      lastRects.set(container, next)
      if (isWorkspace) lastWorkspaceRect = next
    }
  }

  // 扫描当前挂载的所有分段控件并刷新胶囊几何位置。
  function syncAll() {
    rafId = 0
    if (!('querySelectorAll' in containerRoot)) return
    const containers = containerRoot.querySelectorAll<HTMLElement>(SEGMENT_SELECTOR)
    containers.forEach(syncOne)
  }

  // 合并同一帧内的多次变更，避免布局抖动。
  function schedule() {
    if (rafId) return
    rafId = window.requestAnimationFrame(syncAll)
  }

  const mutationObserver = new MutationObserver(schedule)
  mutationObserver.observe(containerRoot, {
    subtree: true,
    childList: true,
    attributes: true,
    attributeFilter: ['aria-pressed', 'aria-selected', 'class'],
  })
  window.addEventListener('resize', schedule)
  const fontsReady = document.fonts?.ready
  if (fontsReady && typeof fontsReady.then === 'function') {
    void fontsReady.then(schedule)
  }
  syncAll()

  return () => {
    mutationObserver.disconnect()
    resizeObserver?.disconnect()
    window.removeEventListener('resize', schedule)
    if (rafId) window.cancelAnimationFrame(rafId)
    promoteIds.forEach(id => window.cancelAnimationFrame(id))
    promoteIds.clear()
  }
}
