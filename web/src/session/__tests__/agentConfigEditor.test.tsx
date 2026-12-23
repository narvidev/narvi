// agentConfigEditor.test.tsx -- the agent config editor (technical plan
// §27.2): a saved document shows in full and as text, never markup; a
// scope with none offers the closed shape's two keys; only a role that may
// manage the scope gets Save and Delete; and the draft is read as a JSON
// object before it is sent, the server naming anything else.
import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type { AgentConfig } from '@narvi/contracts/rest-dtos'

import type { AgentConfigScope } from '../../api/endpoints'
import { agentConfigQueryKeys } from '../../api/queryKeys'
import { AgentConfigEditor } from '../EnvironmentsPanel'
import { AGENT_CONFIG_TEMPLATE, agentConfigText, parseAgentConfigDraft } from '../agentConfigDraft'

const GLOBAL: AgentConfigScope = { kind: 'global' }

function saved(document: AgentConfig['document']): AgentConfig {
  return { scope: 'global', scopeTarget: null, document, createdAt: '2026-12-01T10:00:00Z', updatedAt: '2026-12-02T10:00:00Z' }
}

function render(config: AgentConfig | undefined, canManage: boolean): string {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  if (config) client.setQueryData(agentConfigQueryKeys.detail(GLOBAL), config)
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <AgentConfigEditor scope={GLOBAL} canManage={canManage} />
    </QueryClientProvider>,
  )
}

describe('AgentConfigEditor', () => {
  it('shows a saved document in full, its servers and instructions as text', () => {
    const html = render(saved({ mcpServers: { tracker: { url: 'https://mcp.example.test/v1', headers: { 'X-Team': 'core' } } }, instructions: ['Answer in English.'] }), true)
    expect(html).toContain('https://mcp.example.test/v1')
    expect(html).toContain('X-Team')
    expect(html).toContain('Answer in English.')
    expect(html).toContain('>Save</button>')
    expect(html).toContain('>Delete</button>')
  })

  it('renders a hostile value as text, never markup', () => {
    const html = render(saved({ instructions: ['<script>alert(1)</script>'] }), true)
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;')
  })

  it('offers neither Save nor Delete to a role that may not manage the scope, and the text is read-only', () => {
    const html = render(saved({ instructions: ['Be brief.'] }), false)
    expect(html).not.toContain('>Save</button>')
    expect(html).not.toContain('>Delete</button>')
    expect(html).toContain('readOnly=""')
  })

  it('names the closed shape beside the text', () => {
    const html = render(saved({}), true)
    expect(html).toContain('<code>mcpServers</code>')
    expect(html).toContain('<code>instructions</code>')
  })

  it('says where a credential goes, and shows a secret reference by its name alone', () => {
    const html = render(saved({ mcpServers: { tracker: { url: 'https://mcp.example.test/v1', secretHeaders: { Authorization: { secret: 'TRACKER_TOKEN', prefix: 'Bearer ' } } } } }), true)
    expect(html).toContain('<code>secretEnv</code>')
    expect(html).toContain('<code>secretHeaders</code>')
    expect(html).toContain('TRACKER_TOKEN')
  })
})

describe('the agent config draft', () => {
  it('starts, where no document is saved, from the closed shape with nothing in it', () => {
    expect(JSON.parse(AGENT_CONFIG_TEMPLATE)).toEqual({ mcpServers: {}, instructions: [] })
  })

  it('shows a saved document as indented JSON that reads back the same', () => {
    const document = { mcpServers: { docs: { command: '/usr/local/bin/docs-mcp', args: ['--stdio'] } } }
    const text = agentConfigText(document)
    expect(text).toContain('\n  "mcpServers"')
    expect(parseAgentConfigDraft(text)).toEqual({ document })
  })

  it.each([
    ['not JSON', '{"mcpServers":', 'Not valid JSON.'],
    ['an array', '[]', 'Must be a JSON object.'],
    ['null', 'null', 'Must be a JSON object.'],
    ['a string', '"x"', 'Must be a JSON object.'],
  ])('refuses %s before sending it', (_, text, error) => {
    expect(parseAgentConfigDraft(text)).toEqual({ error })
  })

  it('sends any JSON object as it is, the server checking the closed shape', () => {
    expect(parseAgentConfigDraft('{"permission":{"edit":"allow"}}')).toEqual({ document: { permission: { edit: 'allow' } } })
  })
})
