import aihubmix from '@lobehub/icons-static-svg/icons/aihubmix.svg'
import anthropic from '@lobehub/icons-static-svg/icons/anthropic.svg'
import azure from '@lobehub/icons-static-svg/icons/azure.svg'
import cloudflare from '@lobehub/icons-static-svg/icons/cloudflare.svg'
import deepseek from '@lobehub/icons-static-svg/icons/deepseek.svg'
import gemini from '@lobehub/icons-static-svg/icons/gemini.svg'
import google from '@lobehub/icons-static-svg/icons/google.svg'
import kimi from '@lobehub/icons-static-svg/icons/kimi.svg'
import magpie from '@lobehub/icons-static-svg/icons/magpie.svg'
import minimax from '@lobehub/icons-static-svg/icons/minimax.svg'
import moonshot from '@lobehub/icons-static-svg/icons/moonshot.svg'
import ollama from '@lobehub/icons-static-svg/icons/ollama.svg'
import openai from '@lobehub/icons-static-svg/icons/openai.svg'
import opencode from '@lobehub/icons-static-svg/icons/opencode.svg'
import openrouter from '@lobehub/icons-static-svg/icons/openrouter.svg'
import qwen from '@lobehub/icons-static-svg/icons/qwen.svg'
import volcengine from '@lobehub/icons-static-svg/icons/volcengine.svg'
import zai from '@lobehub/icons-static-svg/icons/zai.svg'
import { Globe } from 'lucide-react'
import type { Protocol } from '../lib/models'

const logos = new Map(
  Object.entries({
    aihubmix,
    anthropic,
    azure,
    azureopenai: azure,
    cloudflareaigateway: cloudflare,
    deepseek,
    gemini,
    google,
    googlegemini: gemini,
    kimi,
    kimicodingplan: kimi,
    magpie,
    minimax,
    moonshot,
    moonshotai: moonshot,
    ollama,
    openai,
    opencodego: opencode,
    openrouter,
    qwen,
    volcengine,
    zai,
    zaicodingplan: zai,
  }),
)

export function ProviderLogo({ name, protocol, preset }: { name: string; protocol?: Protocol; preset?: string }) {
  const brand = (preset || name).toLowerCase().replace(/[.\s_-]+/g, '')
  const src = logos.get(brand) ?? (protocol && logos.get(protocol))
  if (!src) return <Globe size={16} className="shrink-0 text-neutral-500" aria-hidden />
  return <img src={src} alt="" draggable={false} className="size-4 shrink-0 object-contain opacity-60 [filter:var(--logo-filter)]" />
}
