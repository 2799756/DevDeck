// 使用模态对话框隔离底层快捷键，只有明确点击确认才放行。
export async function confirmAction(title: string, message: string, danger = false): Promise<boolean> {
  const dialog = window.document.getElementById('confirmDialog') as HTMLDialogElement | null
  if (!dialog || dialog.open || dialog.onclose) return false
  dialog.querySelector('#confirmTitle')!.textContent = title
  dialog.querySelector('#confirmMessage')!.textContent = message
  const accept = dialog.querySelector('#confirmAccept')!
  accept.className = danger ? 'dangerBtn' : 'primaryBtn'
  accept.textContent = danger ? title : '确认'
  dialog.returnValue = ''
  return new Promise(resolve => {
    dialog.onclose = () => {
      dialog.onclose = null
      resolve(dialog.returnValue === 'accept')
    }
    dialog.showModal()
  })
}
