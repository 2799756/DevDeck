const maxImageBytes = 10 * 1024 * 1024
export const maxMessageImageBytes = 80 * 1024 * 1024
const maxEdge = 4096

// Windows 可能不给手机照片提供 MIME 类型。
function isHeic(file: Blob) {
  return /^image\/hei[cf](-sequence)?$/i.test(file.type) || ('name' in file && /\.hei[cf]$/i.test(String(file.name)))
}

// 区分图片和文本，避免将二进制图片交给 UTF-8 解码器。
export function isImageFile(file: Blob) {
  return file.type.startsWith('image/') || isHeic(file) || ('name' in file && /\.(png|jpe?g|webp)$/i.test(String(file.name)))
}

// 根据 Base64 填充计算原始大小，不复制和解码已有图片。
export function imageBytes(url: string) {
  const length = url.length - url.indexOf(',') - 1
  return Math.floor(length * 3 / 4) - (url.endsWith('==') ? 2 : url.endsWith('=') ? 1 : 0)
}

// HEIC 解码器按需加载，普通截图使用浏览器原生解码。
async function decodeImage(file: Blob) {
  if (!isHeic(file)) return createImageBitmap(file)
  const modulePath = '/heic.js'
  const decoder: typeof import('heic-to/csp') = await import(modulePath)
  return decoder.heicTo({ blob: file, type: 'bitmap' })
}

// 优先保留截图的无损编码，照片和超过容量的图片再使用 JPEG。
function encode(canvas: HTMLCanvasElement, type: string) {
  return new Promise<Blob>((resolve, reject) => {
    canvas.toBlob(blob => blob ? resolve(blob) : reject(new Error('图片编码失败')), type, 0.92)
  })
}

// 合规原图直接发送，超限图片等比缩小，转换 JPEG 前填白透明背景。
export async function prepareImage(file: Blob): Promise<Blob> {
  const bitmap = await decodeImage(file).catch(() => { throw new Error('无法解码图片，请检查文件格式或是否损坏') })
  try {
    const edge = Math.max(bitmap.width, bitmap.height)
    const original = file.type === 'image/png' || file.type === 'image/jpeg'
    if (original && !isHeic(file) && file.size <= maxImageBytes && edge <= maxEdge) return file
    const canvas = document.createElement('canvas')
    const ctx = canvas.getContext('2d')
    if (!ctx) throw new Error('无法创建图片画布')
    try {
      let scale = Math.min(1, maxEdge / edge)
      let lossless = !isHeic(file) && file.type !== 'image/jpeg'
      while (true) {
        canvas.width = Math.max(1, Math.round(bitmap.width * scale))
        canvas.height = Math.max(1, Math.round(bitmap.height * scale))
        ctx.imageSmoothingQuality = 'high'
        ctx.drawImage(bitmap, 0, 0, canvas.width, canvas.height)
        if (lossless) {
          const png = await encode(canvas, 'image/png')
          if (png.size <= maxImageBytes) return png
          lossless = false
        }
        ctx.globalCompositeOperation = 'destination-over'
        ctx.fillStyle = '#fff'
        ctx.fillRect(0, 0, canvas.width, canvas.height)
        const jpeg = await encode(canvas, 'image/jpeg')
        if (jpeg.size <= maxImageBytes) return jpeg
        if (Math.max(canvas.width, canvas.height) <= 1) throw new Error('图片压缩后仍超过 10 MiB')
        scale *= 0.9 * Math.sqrt(maxImageBytes / jpeg.size)
      }
    } finally {
      canvas.width = canvas.height = 1
    }
  } finally {
    bitmap.close()
  }
}
