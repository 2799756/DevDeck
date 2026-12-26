import { ref } from 'vue'

// 跟踪原生模态确认框开启状态，便于在桌面壳中自动暂隐右侧原生 WebView2。
export const confirmOpen = ref(false)

type QueuedNotice = {
  title: string
  message: string
  actionLabel: string
  resolve: (accepted: boolean) => void
}

const noticeQueue: QueuedNotice[] = []
let activeNoticeKey = ''

function dialogElements() {
  const dialog = window.document.getElementById('confirmDialog') as HTMLDialogElement | null
  if (!dialog) return null
  const titleEl = dialog.querySelector('#confirmTitle') as HTMLElement | null
  const msgEl = dialog.querySelector('#confirmMessage') as HTMLElement | null
  const cancelBtn = (dialog.querySelector('#confirmCancel') || dialog.querySelector('button[value="cancel"]')) as HTMLButtonElement | null
  const acceptBtn = dialog.querySelector('#confirmAccept') as HTMLButtonElement | null
  if (!titleEl || !msgEl || !acceptBtn) return null
  return { dialog, titleEl, msgEl, cancelBtn, acceptBtn }
}

function drainNoticeQueue() {
  if (!noticeQueue.length) return
  const next = noticeQueue.shift()!
  void openNoticeNow(next)
}

function openNoticeNow(item: QueuedNotice) {
  const els = dialogElements()
  if (!els || els.dialog.open || els.dialog.onclose) {
    if (els) noticeQueue.unshift(item)
    else item.resolve(false)
    return
  }
  const { dialog, titleEl, msgEl, cancelBtn, acceptBtn } = els
  activeNoticeKey = item.title + '\0' + item.message
  titleEl.textContent = item.title
  msgEl.textContent = item.message
  if (cancelBtn) {
    if (item.actionLabel) {
      cancelBtn.hidden = false
      cancelBtn.textContent = '知道了'
    } else {
      cancelBtn.hidden = true
      cancelBtn.textContent = '取消'
    }
  }
  acceptBtn.className = 'primaryBtn'
  acceptBtn.textContent = item.actionLabel || '知道了'
  dialog.returnValue = ''
  dialog.onclose = () => {
    dialog.onclose = null
    activeNoticeKey = ''
    confirmOpen.value = false
    item.resolve(dialog.returnValue === 'accept')
    void Promise.resolve().then(drainNoticeQueue)
  }
  confirmOpen.value = true
  try {
    dialog.showModal()
    if (!item.actionLabel) acceptBtn.focus?.()
  } catch {
    dialog.onclose = null
    activeNoticeKey = ''
    confirmOpen.value = false
    item.resolve(false)
  }
}

// 使用模态对话框隔离底层快捷键，只有明确点击确认才放行。
export async function confirmAction(title: string, message: string, danger = false): Promise<boolean> {
  const els = dialogElements()
  if (!els || els.dialog.open || els.dialog.onclose) return false
  const { dialog, titleEl, msgEl, cancelBtn, acceptBtn } = els
  titleEl.textContent = title
  msgEl.textContent = message
  if (cancelBtn) {
    cancelBtn.hidden = false
    cancelBtn.textContent = '取消'
  }
  acceptBtn.className = danger ? 'dangerBtn' : 'primaryBtn'
  acceptBtn.textContent = danger ? title : '确认'
  dialog.returnValue = ''
  return new Promise(resolve => {
    dialog.onclose = () => {
      dialog.onclose = null
      confirmOpen.value = false
      resolve(dialog.returnValue === 'accept')
      void Promise.resolve().then(drainNoticeQueue)
    }
    confirmOpen.value = true
    try {
      dialog.showModal()
    } catch {
      dialog.onclose = null
      confirmOpen.value = false
      resolve(false)
    }
  })
}

// 复用统一玻璃对话框展示宿主提示，自动排队去重并在关闭后继续弹出后续消息。
export function showNoticeDialog(title: string, message: string, actionLabel = ''): Promise<boolean> {
  const cleanTitle = title.trim() || '提示'
  const cleanMessage = message.trim()
  if (!cleanMessage) return Promise.resolve(false)
  const key = cleanTitle + '\0' + cleanMessage
  if (key === activeNoticeKey || noticeQueue.some(item => item.title + '\0' + item.message === key)) {
    return Promise.resolve(false)
  }
  return new Promise(resolve => {
    const item: QueuedNotice = { title: cleanTitle, message: cleanMessage, actionLabel: actionLabel.trim(), resolve }
    const els = dialogElements()
    if (!els) {
      resolve(false)
      return
    }
    if (els.dialog.open || els.dialog.onclose) {
      noticeQueue.push(item)
      return
    }
    openNoticeNow(item)
  })
}
