import { useRef, useState, type PointerEvent } from 'react'
import { Button, Dialog } from '@quail/ui'

type Props = { onClose: () => void; onAttach: (preview: string) => void }

export function SketchDialog({ onClose, onAttach }: Props) {
  const canvas = useRef<HTMLCanvasElement>(null)
  const [blank, setBlank] = useState(true)

  function clear() {
    const surface = canvas.current!
    const ctx = surface.getContext('2d')!
    ctx.fillStyle = 'white'
    ctx.fillRect(0, 0, surface.width, surface.height)
    setBlank(true)
  }

  function draw(e: PointerEvent<HTMLCanvasElement>) {
    const surface = e.currentTarget
    const start = e.type === 'pointerdown'
    if (!e.isPrimary || (start ? e.button !== 0 : !surface.hasPointerCapture(e.pointerId))) return
    const rect = surface.getBoundingClientRect()
    const x = ((e.clientX - rect.left) * surface.width) / rect.width
    const y = ((e.clientY - rect.top) * surface.height) / rect.height
    const ctx = surface.getContext('2d')!
    if (start) {
      surface.setPointerCapture(e.pointerId)
      if (blank) clear()
      ctx.strokeStyle = '#252525'
      ctx.lineWidth = 4
      ctx.lineCap = 'round'
      ctx.beginPath()
      ctx.moveTo(x, y)
      setBlank(false)
    }
    ctx.lineTo(x, y)
    ctx.stroke()
    ctx.beginPath()
    ctx.moveTo(x, y)
  }

  return (
    <Dialog title="绘制草图" onClose={onClose} className="rounded-xl">
      <canvas
        ref={canvas}
        aria-label="草图画布"
        width={960}
        height={600}
        className="block w-full bg-[#fff] touch-none cursor-crosshair rounded-lg ring-1 ring-line"
        onPointerDown={draw}
        onPointerMove={draw}
      />
      <div className="mt-4 flex gap-2">
        <Button variant="ghost" className="mr-auto" disabled={blank} onClick={clear}>
          清空
        </Button>
        <Button onClick={onClose}>取消</Button>
        <Button variant="primary" disabled={blank} onClick={() => onAttach(canvas.current!.toDataURL())}>
          添加草图
        </Button>
      </div>
    </Dialog>
  )
}
