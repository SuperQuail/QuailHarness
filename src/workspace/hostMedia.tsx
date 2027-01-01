import { useEffect, useRef, useState } from 'react'
import { LoaderCircle, Square, Volume2 } from 'lucide-react'
import { IconButton } from '@quail/ui'
import { useHostDocument } from '../lib/hostSettings'
import { call } from './host'

const maxBytes = 4 * 1024 * 1024
export const imageFormats = ['image/png', 'image/jpeg', 'image/gif', 'image/webp']
const problem = (e: unknown) => e instanceof Error ? e.message : '处理失败，请重试'

function base64(data: Uint8Array) {
  let binary = ''
  for (let i = 0; i < data.length; i += 8192) binary += String.fromCharCode(...data.subarray(i, i + 8192))
  return btoa(binary)
}

export function clipboardImages(data: DataTransfer) {
  const files = Array.from(data.files)
  if (!files.length) {
    for (const item of data.items) {
      const file = item.kind === 'file' && item.getAsFile()
      if (file) files.push(file)
    }
  }
  return files.filter(file => file.type.startsWith('image/')).map(file => {
    // The host checks the extension against the image MIME type.
    if (file.name.includes('.')) return file
    const name = `${file.name || '粘贴图片'}.${file.type.slice('image/'.length)}`
    return new File([file], name, { type: file.type })
  })
}

export async function readAttachments(files: File[], vision: boolean) {
  if (files.length > 12 || files.reduce((total, file) => total + file.size, 0) > maxBytes)
    throw Error('每次最多 12 个附件，合计不超过 4 MiB')
  const attachments = []
  for (const file of files) {
    if (!file.size) throw Error(`文件为空，无法添加「${file.name}」`)
    const image = imageFormats.includes(file.type)
    if (image && !vision) throw Error('当前模型未启用图像输入')
    if (file.type.startsWith('image/') && !image) throw Error('仅支持 PNG、JPEG、GIF 和 WebP 图片')
    const bytes = new Uint8Array(await file.arrayBuffer())
    if (!image) {
      try {
        if (bytes.includes(0)) throw Error()
        new TextDecoder('utf-8', { fatal: true }).decode(bytes)
      } catch {
        throw Error(`「${file.name}」需要使用 UTF-8 文本或受支持的图片格式`)
      }
    }
    const data = base64(bytes)
    const preview = image ? `data:${file.type};base64,${data}` : undefined
    attachments.push({ name: file.name, mime: image ? file.type : 'text/plain', data, preview })
  }
  return attachments
}

export async function sketchAttachment(preview: string) {
  const prefix = 'data:image/png;base64,'
  if (!preview.startsWith(prefix) || preview.length > Math.ceil(maxBytes / 3) * 4 + prefix.length)
    throw Error('草图不是有效的 PNG，或超过了 4 MiB')
  return { name: '草图.png', mime: 'image/png', data: preview.slice(prefix.length) }
}

export async function transcribe(wav: Uint8Array, adapterID: string, signal: AbortSignal) {
  signal.throwIfAborted()
  const result = await call<{ text: string }>('transcribe', {
    adapterID, action: 'audio/wav', text: base64(wav),
  }, signal)
  // A silent segment may legitimately have no text. The caller checks the whole recording.
  if (typeof result.text !== 'string') throw Error('语音识别服务未返回有效结果')
  return result.text.trim()
}

let activeSpeech: AbortController | undefined
export function SpeakButton({ text }: { text: string }) {
  const { document: settings } = useHostDocument()
  const [status, setStatus] = useState<'idle' | 'loading' | 'playing'>('idle')
  const [error, setError] = useState('')
  const request = useRef<AbortController | null>(null)
  const model = settings?.preferences.tts
  useEffect(() => () => request.current?.abort(), [text, model])
  if (!model || !text.trim()) return null
  async function speak() {
    if (request.current) return request.current.abort()
    activeSpeech?.abort()
    const controller = new AbortController()
    activeSpeech = request.current = controller
    const audio = new Audio()
    let url = ''
    function stop() {
      audio.pause()
      if (url) URL.revokeObjectURL(url)
      if (request.current === controller) {
        request.current = null
        setStatus('idle')
      }
      if (activeSpeech === controller) activeSpeech = undefined
    }
    controller.signal.addEventListener('abort', stop, { once: true })
    setStatus('loading')
    setError('')
    try {
      if (Array.from(text).length > 4000) throw Error('单次朗读上限为 4000 字')
      const result = await call<{ audio: string; mime: string }>('speak', { text, modelID: model }, controller.signal)
      if (controller.signal.aborted) return
      const bytes = Uint8Array.from(atob(result.audio), c => c.charCodeAt(0))
      url = URL.createObjectURL(new Blob([bytes], { type: result.mime }))
      audio.onended = stop
      audio.onerror = () => { if (!controller.signal.aborted) setError('音频播放失败'); stop() }
      audio.src = url
      await audio.play()
      if (!controller.signal.aborted) setStatus('playing')
    } catch (e) {
      if (!controller.signal.aborted) setError(problem(e))
      stop()
    }
  }
  return <span className="inline-flex items-center gap-1 text-xs text-muted">
    <IconButton label={status === 'idle' ? '朗读' : '停止朗读'} onClick={speak} className="size-6">
      {status === 'loading' ? <LoaderCircle size={14} className="animate-spin" /> : status === 'playing' ? <Square size={13} /> : <Volume2 size={14} />}
    </IconButton>
    {error && <span role="alert">{error}</span>}
  </span>
}
