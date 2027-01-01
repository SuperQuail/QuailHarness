import { hostRoute, post, records } from './host'
import type { SpeechAdapter } from '../lib/hostSettings'

const maxRecordingBytes = 4 * 1024 * 1024
const rate = 16000
export const audioFormats = ['audio/webm', 'audio/ogg', 'audio/wav', 'audio/mpeg', 'audio/mp4']

/** A browser recording or file, or native 16 kHz mono PCM16 samples. */
export type AudioClip = Blob | Int16Array

export type Recording = {
  level: () => number
  finish: () => void
}

type Started = (recording: Recording) => void
type Recorded = { clip: AudioClip; confirmed: boolean }

const silentMessage = '没有录到声音，请检查麦克风或选择其他文件'

// Native windows must never fall back to a WebView2 permission request.
export function recordAudio(adapter: SpeechAdapter, signal: AbortSignal, started: Started): Promise<Recorded> {
  signal.throwIfAborted()
  if (hostRoute === 'native') return desktopRecording(adapter, signal, started)
  return browserRecording(adapter, signal, started)
}

async function desktopRecording(adapter: SpeechAdapter, signal: AbortSignal, started: Started): Promise<Recorded> {
  const key = (window as Window & { qhMicrophoneKey?: () => string }).qhMicrophoneKey?.()
  if (!key) throw Error('请在主窗口点击麦克风重试')
  const stop = new AbortController()
  const stream = AbortSignal.any([signal, stop.signal])
  let confirmed = false
  let complete = false
  let expired = false
  let level = 0
  const maxSamples = adapter.captureSeconds * rate
  let pcm = new Int16Array(rate)
  let length = 0
  let audible = false
  let pendingByte = -1
  const timer = window.setTimeout(() => {
    expired = true
    stop.abort()
  }, adapter.captureSeconds * 1000)
  try {
    const response = await post('captureAudio', { key, adapterID: adapter.id }, stream)
    for await (const part of records<{ pcm?: string; done?: boolean }>(response)) {
      if (stream.aborted) break
      if (part.done) {
        complete = true
        break
      }
      const chunk = atob(part.pcm ?? '')
      if (!chunk.length) throw Error('录音数据无效')
      // A PCM frame boundary can split a 16-bit sample; carry the odd byte over.
      const data = pendingByte >= 0 ? String.fromCharCode(pendingByte) + chunk : chunk
      pendingByte = data.length % 2 ? data.charCodeAt(data.length - 1) : -1
      const count = data.length >> 1
      if (!count) continue
      if (length + count > maxSamples) throw Error('录音数据超出采集上限')
      if (length + count > pcm.length) {
        const capacity = Math.min(maxSamples, Math.max(length + count, pcm.length * 2))
        const next = new Int16Array(capacity)
        next.set(pcm.subarray(0, length))
        pcm = next
      }
      const first = length === 0
      let power = 0
      for (let i = 0; i < count; i++) {
        let value = data.charCodeAt(i * 2) | (data.charCodeAt(i * 2 + 1) << 8)
        if (value >= 0x8000) value -= 0x10000
        pcm[length++] = value
        if (value !== 0) audible = true
        power += value * value
      }
      level = Math.sqrt(power / count) / 32768
      if (first) started({
        level: () => level,
        finish() {
          if (confirmed || complete) return
          confirmed = true
          stop.abort()
        },
      })
    }
  } catch (error) {
    if (!confirmed && !expired && !signal.aborted) throw error
  } finally {
    window.clearTimeout(timer)
    stop.abort()
  }
  signal.throwIfAborted()
  if (!confirmed && !complete && !expired) throw Error('录音中断，请检查麦克风')
  if (!length || !audible) throw Error(silentMessage)
  return { clip: pcm.subarray(0, length), confirmed }
}

// Only an explicit finish authorizes transcription. A deadline or a lost
// microphone can stop MediaRecorder independently of the user's decision.
async function browserRecording(adapter: SpeechAdapter, signal: AbortSignal, started: Started): Promise<Recorded> {
  if (!navigator.mediaDevices?.getUserMedia || typeof MediaRecorder === 'undefined')
    throw Error('当前环境不支持录音')
  const stream = await navigator.mediaDevices.getUserMedia({ audio: true }).catch((error: DOMException) => {
    if (error.name === 'NotAllowedError') throw Error('麦克风访问被拒绝，请在系统或浏览器设置中允许访问')
    if (error.name === 'NotFoundError') throw Error('未找到麦克风，请检查设备连接')
    throw Error('无法使用麦克风，请检查设备是否被占用')
  })
  let deadline: number | undefined
  let recorder: MediaRecorder
  let context: AudioContext | undefined
  function stop() {
    if (recorder.state === 'recording') recorder.stop()
  }
  function release() {
    stream.getTracks().forEach(track => track.stop())
  }
  function abort() {
    stop()
    release()
  }
  try {
    signal.throwIfAborted()
    recorder = new MediaRecorder(stream)
    let level = () => 0
    try {
      context = new AudioContext()
      const analyser = context.createAnalyser()
      context.createMediaStreamSource(stream).connect(analyser)
      void context.resume().catch(() => {})
      const samples = new Float32Array(analyser.fftSize)
      level = () => {
        analyser.getFloatTimeDomainData(samples)
        let power = 0
        for (const sample of samples) power += sample * sample
        return Math.sqrt(power / samples.length)
      }
    } catch {
      // Recording can still proceed when a live analyser is unavailable.
    }
    const chunks: Blob[] = []
    let confirmed = false
    const clip = await new Promise<Blob>((resolve, reject) => {
      recorder.ondataavailable = ({ data }) => {
        if (data.size) chunks.push(data)
      }
      recorder.onstop = () => resolve(new Blob(chunks, { type: recorder.mimeType }))
      recorder.onerror = () => reject(Error('录音中断，请检查麦克风后重试'))
      recorder.start(1000)
      signal.addEventListener('abort', abort, { once: true })
      if (signal.aborted) abort()
      deadline = window.setTimeout(stop, adapter.captureSeconds * 1000)
      started({
        level,
        finish() {
          if (recorder.state !== 'recording') return
          confirmed = true
          stop()
        },
      })
    })
    signal.throwIfAborted()
    return { clip, confirmed }
  } finally {
    window.clearTimeout(deadline)
    signal.removeEventListener('abort', abort)
    release()
    void context?.close().catch(() => {})
  }
}

// Decode compressed browser audio once, then cut by PCM samples so neither the
// duration cap nor the WAV byte cap ever stops the microphone mid-recording.
export async function recordingSegments(clip: AudioClip, adapter: SpeechAdapter, signal: AbortSignal): Promise<Uint8Array[]> {
  signal.throwIfAborted()
  const maxSamples = Math.min(adapter.maxSeconds * rate, Math.floor((maxRecordingBytes - 44) / 2))
  if (!(maxSamples > 0)) throw Error('识别分段时长无效')
  const segments: Uint8Array[] = []

  if (clip instanceof Blob) {
    if (!clip.size || (clip instanceof File && clip.size > maxRecordingBytes)) throw Error('录音不能为空或超过 4 MiB')
    const format = clip.type.split(';')[0]
    if (clip.type && !audioFormats.includes(format)) throw Error('请选择 WebM、OGG、WAV、MP3 或 M4A 音频')
    const decoder = new OfflineAudioContext(1, 1, rate)
    const audio = await decoder.decodeAudioData(await clip.arrayBuffer()).catch(() => {
      signal.throwIfAborted()
      throw Error('无法解码音频，请重新录音或选择其他文件')
    })
    signal.throwIfAborted()
    if (!audio.length || audio.numberOfChannels < 1 || audio.numberOfChannels > 2) throw Error('请选择单声道或双声道录音')
    const left = audio.getChannelData(0)
    const right = audio.numberOfChannels === 2 ? audio.getChannelData(1) : left
    for (let start = 0; start < audio.length; start += maxSamples) {
      signal.throwIfAborted()
      const count = Math.min(maxSamples, audio.length - start)
      const bytes = new Uint8Array(44 + count * 2)
      const view = new DataView(bytes.buffer)
      let audible = false
      for (let i = 0; i < count; i++) {
        const sample = Math.max(-1, Math.min(1, (left[start + i] + right[start + i]) / 2))
        const value = Math.round(sample * (sample < 0 ? 32768 : 32767))
        if (value !== 0) audible = true
        view.setInt16(44 + i * 2, value, true)
      }
      if (audible) {
        writeWAVHeader(bytes)
        segments.push(bytes)
      }
    }
  } else {
    const pcm = clip
    for (let start = 0; start < pcm.length; start += maxSamples) {
      signal.throwIfAborted()
      const count = Math.min(maxSamples, pcm.length - start)
      let audible = false
      for (let i = start; i < start + count; i++) {
        if (pcm[i] !== 0) {
          audible = true
          break
        }
      }
      if (!audible) continue
      const bytes = new Uint8Array(44 + count * 2)
      const view = new DataView(bytes.buffer)
      for (let i = 0; i < count; i++) view.setInt16(44 + i * 2, pcm[start + i], true)
      writeWAVHeader(bytes)
      segments.push(bytes)
    }
  }

  if (!segments.length) throw Error(silentMessage)
  return segments
}

function writeWAVHeader(bytes: Uint8Array) {
  const view = new DataView(bytes.buffer)
  const text = new TextEncoder()
  bytes.set(text.encode('RIFF'))
  view.setUint32(4, bytes.length - 8, true)
  bytes.set(text.encode('WAVEfmt '), 8)
  view.setUint32(16, 16, true)
  view.setUint16(20, 1, true)
  view.setUint16(22, 1, true)
  view.setUint32(24, rate, true)
  view.setUint32(28, rate * 2, true)
  view.setUint16(32, 2, true)
  view.setUint16(34, 16, true)
  bytes.set(text.encode('data'), 36)
  view.setUint32(40, bytes.length - 44, true)
}
