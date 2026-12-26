import { computed, onUnmounted, ref, watch, type Ref } from 'vue'
import { imageBytes, isImageFile } from '../images'

const maxBytes = 12 * 1024 * 1024

// 用系统图片解码器处理 iPhone 照片的方向，重新编码去掉定位等 EXIF 信息。
async function encodePhoto(file: File) {
  const src = URL.createObjectURL(file)
  const img = new Image()
  const canvas = document.createElement('canvas')
  try {
    img.src = src
    await img.decode()
    const scale = Math.min(1, 2560 / Math.max(img.naturalWidth, img.naturalHeight))
    canvas.width = Math.max(1, Math.round(img.naturalWidth * scale))
    canvas.height = Math.max(1, Math.round(img.naturalHeight * scale))
    const ctx = canvas.getContext('2d')
    if (!ctx) throw Error()
    ctx.fillStyle = '#fff'
    ctx.fillRect(0, 0, canvas.width, canvas.height)
    ctx.drawImage(img, 0, 0, canvas.width, canvas.height)
    let url = file.type === 'image/png' ? canvas.toDataURL('image/png') : ''
    if (!url || imageBytes(url) > 3 * 1024 * 1024) url = canvas.toDataURL('image/jpeg', .9)
    if (!url.startsWith('data:image/') || imageBytes(url) > 10 * 1024 * 1024) throw Error()
    return url
  } finally {
    canvas.width = canvas.height = 0
    URL.revokeObjectURL(src)
  }
}

export function usePhotos(key: () => string, enabled: () => boolean, notice: Ref<string>) {
  const drafts = ref<Record<string, string[]>>({})
  const photos = computed(() => drafts.value[key()] || [])
  const processing = ref(false)
  const preview = ref('')
  const fileInput = ref<HTMLInputElement>()
  let generation = 0
  let chosenKey = ''
  function clearPhotos() {
    generation++
    processing.value = false
    drafts.value = {}
    preview.value = chosenKey = ''
  }
  onUnmounted(clearPhotos)
  watch(key, () => { preview.value = '' })

  async function add(files: File[], target: string) {
    if (!files.length || processing.value || !enabled() || target !== key()) return
    const seq = generation
    processing.value = true
    notice.value = ''
    try {
      for (const file of files) {
        if ((drafts.value[target]?.length || 0) >= 6) {
          notice.value = '每条消息最多添加 6 张图片'
          break
        }
        try {
          if (!isImageFile(file) || file.type === 'image/svg+xml') throw Error()
          const url = await encodePhoto(file)
          if (seq !== generation) return
          const list = drafts.value[target] || []
          if (list.reduce((sum, img) => sum + imageBytes(img), imageBytes(url)) > maxBytes) {
            notice.value = '图片合计超过 12 MiB，请分批发送'
            break
          }
          drafts.value[target] = [...list, url]
        } catch {
          if (seq !== generation) return
          if (target === key()) notice.value = '图片读取失败，请尝试 JPEG、PNG 或截图'
        }
      }
    } finally {
      if (seq === generation) processing.value = false
    }
  }
  function choosePhoto() {
    chosenKey = key()
    fileInput.value?.click()
  }
  function readPhotos(event: Event) {
    const input = event.target as HTMLInputElement
    const files = Array.from(input.files || [])
    input.value = ''
    void add(files, chosenKey)
  }
  function pastePhotos(event: ClipboardEvent) {
    const files = Array.from(event.clipboardData?.files || []).filter(isImageFile)
    if (!files.length || !enabled()) return
    event.preventDefault()
    void add(files, key())
  }
  function removePhoto(index: number) {
    drafts.value[key()] = photos.value.filter((_, i) => i !== index)
  }
  function sentPhotos(target: string, sent: string[]) {
    if (drafts.value[target] === sent) delete drafts.value[target]
  }
  return { photos, processing, preview, fileInput, choosePhoto, readPhotos, pastePhotos, removePhoto, clearPhotos, sentPhotos }
}
