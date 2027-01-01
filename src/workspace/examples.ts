import type { DiffLine, Project } from './types'

const D_SORT: DiffLine[] = [
  [' ', '  const list = [...sessions];'],
  ['-', '  return list.sort((a, b) => a.createdAt - b.createdAt);'],
  ['+', '  return list.sort(byLastActive);'],
  [' ', '}'],
  ['+', ''],
  ['+', 'function byLastActive(a: Session, b: Session) {'],
  ['+', '  if (a.lastActiveAt !== b.lastActiveAt) return b.lastActiveAt - a.lastActiveAt;'],
  ['+', '  return a.id.localeCompare(b.id);'],
  ['+', '}'],
]
const D_PANEL: DiffLine[] = [
  ['+', '  const [onlyUnmerged, setOnlyUnmerged] = useState(false);'],
  ['+', '  const visible = onlyUnmerged ? files.filter(isOpen) : files;'],
  [' ', '  return ('],
  ['-', '    <Panel title="文件">'],
  ['-', '      {files.map(renderFile)}'],
  ['+', '    <Panel title="文件" filter={'],
  ['+', '      <Checkbox checked={onlyUnmerged} onChange={setOnlyUnmerged}>'],
  ['+', '        仅未合并'],
  ['+', '      </Checkbox>'],
  ['+', '    }>'],
  ['+', '      {visible.map(renderFile)}'],
]
const D_SUMMARY: DiffLine[] = [
  [' ', '  const visible = onlyUnmerged ? files.filter(isOpen) : files;'],
  ['+', '  const summary = onlyUnmerged'],
  ['+', '    ? `显示 ${visible.length} / ${files.length} 个文件`'],
  ['+', '    : `${files.length} 个文件`;'],
]
const D_FONT: DiffLine[] = [
  [' ', 'function applyFont(value) {'],
  ['-', '  root.style.setProperty("--chat-size", value + "px");'],
  ['+', '  const size = Math.min(16, Math.max(13, Math.round(Number(value))));'],
  ['+', '  root.style.setProperty("--chat-size", size + "px");'],
  ['+', '}'],
  ['+', 'window.addEventListener("storage", (event) => {'],
  ['+', '  if (event.key === "quail.fontSize") applyFont(event.newValue);'],
  ['+', '});'],
  ['+', 'window.addEventListener("message", (event) => {'],
  ['+', '  if (event.data && event.data.type === "quail.fontSize") applyFont(event.data.value);'],
  ['+', '});'],
]
const D_BADGE: DiffLine[] = [
  [' ', '  <span className="label">任务</span>'],
  ['-', '  <span className="count">{running}</span>'],
  ['+', '  {running > 0 ? <span className="count">{running}</span> : null}'],
]
const D_SERVE: DiffLine[] = [
  [' ', 'exec ollama serve \\'],
  ['-', '  --port 11434'],
  ['+', '  --host 127.0.0.1 --port 11434 \\'],
  ['+', '  || exit 1'],
  ['+', 'curl -sf http://127.0.0.1:11434/api/tags > /dev/null'],
]
const D_DOCS: DiffLine[] = [
  ['+', '# 文档站'],
  ['+', ''],
  ['+', '- 左侧目录按标题层级生成，正文宽度限制在 72 字。'],
  ['+', '- [简介](./intro.md)'],
  ['+', '- [界面](./ui.md)'],
  ['+', '- [设置](./settings.md)'],
  ['+', '- 每页只保留一个示例，不放装饰性插图。'],
]

export const PROJECTS: Project[] = [
  {
    id: 'p1',
    name: 'quail-harness',
    sessions: [
      {
        id: 's1',
        title: '会话排序与文件筛选',
        tokens: 3200,
        messages: [
          {
            role: 'user',
            time: '10:18',
            parts: [
              { t: 'p', text: '把会话列表的排序改成按最近活跃时间，并给文件列表加上「仅未合并」过滤。' },
            ],
          },
          {
            role: 'bot',
            time: '10:19',
            parts: [
              {
                t: 'steps',
                total: '5 步 12.4 秒',
                items: [
                  {
                    icon: 'search',
                    label: '检索 sortSessions 的引用',
                    meta: '3 处',
                    query: 'sortSessions',
                    results: [
                      {
                        path: 'src/workspace/sessionStore.ts',
                        matches: [[42, 'export function sortSessions(sessions: Session[]) {']],
                      },
                      {
                        path: 'src/ui/Rail.tsx',
                        matches: [[118, 'const ordered = sortSessions(project.sessions);']],
                      },
                      {
                        path: 'tests/sessionStore.test.ts',
                        matches: [[27, 'expect(ids(sortSessions(list))).toEqual(["a", "b", "c"]);']],
                      },
                    ],
                  },
                  {
                    icon: 'file',
                    label: '读取 sessionStore.ts',
                    meta: '186 行',
                    path: 'src/workspace/sessionStore.ts',
                    start: 42,
                    lines: [
                      'export function sortSessions(sessions: Session[]) {',
                      '  const list = [...sessions];',
                      '  return list.sort((a, b) => a.createdAt - b.createdAt);',
                      '}',
                    ],
                  },
                  {
                    icon: 'edit',
                    label: '写入 byLastActive 比较函数',
                    meta: '+12 −4',
                    path: 'src/workspace/sessionStore.ts',
                    start: 43,
                    lines: D_SORT,
                  },
                  {
                    icon: 'edit',
                    label: '为文件列表加入过滤',
                    meta: '+26 −8',
                    path: 'src/ui/FileList.tsx',
                    start: 61,
                    lines: D_PANEL,
                  },
                  {
                    icon: 'terminal',
                    label: '运行 vitest',
                    meta: '通过',
                    command: 'vitest run tests/sessionStore.test.ts',
                    output:
                      '✓ tests/sessionStore.test.ts (14 tests)\n\nTest Files  1 passed (1)\n     Tests  14 passed (14)\n  Duration  1.90s',
                    exitCode: 0,
                  },
                ],
              },
              {
                t: 'p',
                text: '两处改动已完成，尚未提交。展开编辑步骤可查看差异。',
              },
              {
                t: 'ul',
                items: [
                  '会话按最近活跃时间降序排列，时间相同时按 ID 排序。历史会话立即生效，无需迁移数据。',
                  '「仅未合并」默认关闭。勾选后，列表只保留待合并和审阅中的文件。',
                ],
              },
            ],
          },
          {
            role: 'user',
            time: '10:22',
            parts: [
              { t: 'p', text: '过滤默认关闭是对的。再确认一下：勾选之后，已合并的文件会从列表里消失吗？' },
            ],
          },
          {
            role: 'bot',
            time: '10:23',
            parts: [
              { t: 'p', text: '会。勾选后显示 2 / 3 个文件，取消勾选就能看到已合并的测试文件。' },
              {
                t: 'steps',
                total: '2 步 3.1 秒',
                items: [
                  {
                    icon: 'search',
                    label: '检查 FileList 的渲染分支',
                    meta: '2 处',
                    query: 'visible',
                    results: [
                      {
                        path: 'src/ui/FileList.tsx',
                        matches: [
                          [62, 'const visible = onlyUnmerged ? files.filter(isOpen) : files;'],
                          [69, '{visible.map(renderFile)}'],
                        ],
                      },
                    ],
                  },
                  {
                    icon: 'edit',
                    label: '补充汇总行文案',
                    meta: '+6 −1',
                    path: 'src/ui/FileList.tsx',
                    start: 62,
                    lines: D_SUMMARY,
                  },
                ],
              },
            ],
          },
        ],
        tasks: [
          { name: 'research', summary: '梳理会话排序规则' },
          { name: 'code-review', summary: '复核未合并文件过滤' },
        ],
      },
      {
        id: 's2',
        title: '设置弹窗字体同步',
        tokens: 1450,
        messages: [
          {
            role: 'user',
            time: '09:40',
            parts: [{ t: 'p', text: '在设置窗口里改了字号，主界面的聊天区没有跟着变。' }],
          },
          {
            role: 'bot',
            time: '09:41',
            parts: [
              {
                t: 'steps',
                total: '3 步 6.8 秒',
                items: [
                  {
                    icon: 'search',
                    label: '检索设置窗口的字号消息',
                    meta: '2 处',
                    query: 'quail.fontSize',
                    results: [
                      {
                        path: 'settings.html',
                        matches: [
                          [81, 'localStorage.setItem("quail.fontSize", String(value));'],
                          [
                            82,
                            'window.opener.postMessage({ type: "quail.fontSize", value }, location.origin);',
                          ],
                        ],
                      },
                    ],
                  },
                  {
                    icon: 'file',
                    label: '定位 workspace.js 的字号应用点',
                    meta: '1 处',
                    path: 'workspace.js',
                    start: 12,
                    lines: [
                      'function applyFont(value) {',
                      '  root.style.setProperty("--chat-size", value + "px");',
                      '}',
                      'applyFont(localStorage.getItem("quail.fontSize") || 13);',
                    ],
                  },
                  {
                    icon: 'edit',
                    label: '补上 storage 与 message 两条同步',
                    meta: '+9 −1',
                    path: 'workspace.js',
                    start: 12,
                    lines: D_FONT,
                  },
                ],
              },
              {
                t: 'p',
                text: '主界面原先只在加载时读取一次 `quail.fontSize`。现在会监听设置窗口的消息和本地存储变化，字号调整后立即生效，关闭设置窗口或刷新页面后仍会保留。',
              },
            ],
          },
        ],
        tasks: [{ name: 'code-review', summary: '复核跨窗口字号同步' }],
      },
      {
        id: 's3',
        title: '任务数量角标',
        tokens: 820,
        messages: [
          { role: 'user', time: '昨天', parts: [{ t: 'p', text: '所有任务结束之后，角标还留在那里。' }] },
          {
            role: 'bot',
            time: '昨天',
            parts: [
              {
                t: 'steps',
                total: '2 步 2.4 秒',
                items: [
                  {
                    icon: 'search',
                    label: '检查角标的渲染条件',
                    meta: '1 处',
                    query: 'running',
                    results: [
                      {
                        path: 'src/ui/Rail.tsx',
                        matches: [[53, '<span className="count">{running}</span>']],
                      },
                    ],
                  },
                  {
                    icon: 'edit',
                    label: '为零时隐藏角标',
                    meta: '+2 −1',
                    path: 'src/ui/Rail.tsx',
                    start: 52,
                    lines: D_BADGE,
                  },
                ],
              },
              { t: 'p', text: '任务全部结束后，右侧「任务」的角标会自动隐藏。' },
            ],
          },
        ],
        tasks: [],
      },
    ],
  },
  {
    id: 'p2',
    name: 'docs-site',
    sessions: [
      {
        id: 's4',
        title: '组件文档骨架',
        tokens: 960,
        messages: [
          {
            role: 'user',
            time: '昨天',
            parts: [{ t: 'p', text: '给文档站搭一个最小骨架：左侧目录，右侧正文，先放三个页面。' }],
          },
          {
            role: 'bot',
            time: '昨天',
            parts: [
              {
                t: 'steps',
                total: '3 步 4.2 秒',
                items: [
                  {
                    icon: 'directory',
                    label: '读取现有目录结构',
                    meta: 'docs/',
                    paths: ['docs/intro.md', 'docs/settings.md', 'docs/ui.md'],
                  },
                  {
                    icon: 'edit',
                    label: '写入索引与三页正文',
                    meta: '+18 −0',
                    path: 'docs/index.md',
                    start: 1,
                    lines: D_DOCS,
                  },
                  {
                    icon: 'terminal',
                    label: '运行静态检查',
                    meta: '通过',
                    command: 'npm run check:links',
                    output: 'Checked 4 files in docs/\n3 links checked, 0 broken',
                    exitCode: 0,
                  },
                ],
              },
              { t: 'p', text: '骨架已就绪：目录按标题层级生成，正文宽度限制在 72 字。' },
              { t: 'ul', items: ['页面：简介、界面、设置。', '每页只保留一个示例，不放装饰性插图。'] },
            ],
          },
        ],
        tasks: [{ name: 'reviewer', summary: '检查文档目录链接' }],
      },
    ],
  },
  {
    id: 'p3',
    name: 'local-agent',
    sessions: [
      {
        id: 's5',
        title: '本地模型连通性',
        tokens: 1210,
        messages: [
          {
            role: 'user',
            time: '周一',
            parts: [{ t: 'p', text: '本地模型一直连不上，帮我看看是哪一步断了。' }],
          },
          {
            role: 'bot',
            time: '周一',
            parts: [
              {
                t: 'steps',
                total: '3 步 5.6 秒',
                items: [
                  {
                    icon: 'terminal',
                    label: '检查服务端口',
                    meta: '127.0.0.1:11434',
                    command: 'curl -sS http://127.0.0.1:11434/api/tags',
                    output: 'curl: (7) Failed to connect to 127.0.0.1 port 11434: Connection refused',
                    exitCode: 7,
                  },
                  {
                    icon: 'file',
                    label: '读取启动脚本',
                    meta: 'scripts/serve.sh',
                    path: 'scripts/serve.sh',
                    start: 8,
                    lines: [D_SERVE[0][1], D_SERVE[1][1]],
                  },
                  {
                    icon: 'edit',
                    label: '修正启动参数',
                    meta: '+3 −1',
                    path: 'scripts/serve.sh',
                    start: 8,
                    lines: D_SERVE,
                  },
                ],
              },
              {
                t: 'p',
                text: '启动脚本缺少 `--host`，导致进程启动后立即退出。已补上参数并加入连通性自检，重启本地服务后生效。',
              },
            ],
          },
        ],
        tasks: [{ name: 'research', summary: '排查本地模型连接失败' }],
      },
    ],
  },
]
