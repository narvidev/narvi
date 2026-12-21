// agentConfigDraft.ts -- the agent config editor's text (technical plan
// §27.2): the MCP servers a session's agent may call and extra
// instructions appended to its own, for any runtime, one document per
// scope. The editor checks only that its text is a JSON object; the server
// checks the closed shape and names where a document is wrong, and the
// editor shows that message as it is.
import type { AgentConfigDocument } from '@narvi/contracts/rest-dtos'

/** AGENT_CONFIG_TEMPLATE is the text offered where no document is saved yet: the closed shape's two keys, empty. */
export const AGENT_CONFIG_TEMPLATE = '{\n  "mcpServers": {},\n  "instructions": []\n}'

/** AgentConfigDraft is the editor's text read as a document to save, or why it is not one. */
export type AgentConfigDraft = { document: AgentConfigDocument } | { error: string }

/** parseAgentConfigDraft reads the editor's text: JSON, and an object. */
export function parseAgentConfigDraft(text: string): AgentConfigDraft {
  let parsed: unknown
  try {
    parsed = JSON.parse(text)
  } catch {
    return { error: 'Not valid JSON.' }
  }
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return { error: 'Must be a JSON object.' }
  return { document: parsed as AgentConfigDocument }
}

/** agentConfigText is a saved document as the editor shows it. */
export function agentConfigText(document: AgentConfigDocument): string {
  return JSON.stringify(document, null, 2)
}
