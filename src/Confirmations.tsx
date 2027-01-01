import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { Actions, Button, Dialog } from '@quail/ui'

type Ask = (message: string, action: string) => Promise<boolean>
type Question = { message: string; action: string; resolve: (result: boolean) => void }
const Context = createContext<Ask | null>(null)

export function useConfirmation() {
  const ask = useContext(Context)
  if (!ask) throw Error('缺少确认对话框')
  return ask
}

export function Confirmations({ children }: { children: ReactNode }) {
  const pending = useRef<Question | null>(null)
  const [question, setQuestion] = useState<Question | null>(null)
  const ask = useCallback<Ask>((message, action) => new Promise(resolve => {
    if (pending.current) return resolve(false)
    pending.current = { message, action, resolve }
    setQuestion(pending.current)
  }), [])
  function settle(result: boolean) {
    if (!question || pending.current !== question) return
    pending.current = null
    setQuestion(null)
    question.resolve(result)
  }
  useEffect(() => () => { pending.current?.resolve(false) }, [])
  return <Context.Provider value={ask}>
    {children}
    {question && <Dialog title={question.action} onClose={() => settle(false)} aria-describedby="confirm-message">
      <div id="confirm-message" className="whitespace-pre-wrap text-sm leading-relaxed wrap-anywhere">{question.message}</div>
      <Actions className="mt-4">
        <Button data-autofocus onClick={() => settle(false)}>取消</Button>
        <Button variant="primary" onClick={() => settle(true)}>{question.action}</Button>
      </Actions>
    </Dialog>}
  </Context.Provider>
}
