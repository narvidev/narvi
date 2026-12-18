// Mounting hooks, and clicking a view's buttons, in plain Node (vitest.config.ts:
// no DOM). A probe renders nothing, so react-dom's client renderer needs only
// a container to mount into: the few properties it reads of one, its
// document and window, stand in for a browser's. A view is clicked without a
// DOM by resolving it inline -- every function component called in the
// probe's own render, so its hooks are the probe's -- and calling a button's
// real onClick, as decisionInboxRendering.test.tsx does; a component named
// opaque, by itself or by its name, stays one node, its props and its key
// kept, its hooks never run.
import { isValidElement, type ReactElement, type ReactNode } from 'react'

export function headlessContainer(): { container: Element; view: object } {
  const listeners = { addEventListener() {}, removeEventListener() {} }
  const view = { HTMLIFrameElement: class {}, document: null as unknown, event: undefined, ...listeners }
  const document = { nodeType: 9, nodeName: '#document', defaultView: view, activeElement: null, body: null, ...listeners }
  view.document = document
  const container = { nodeType: 1, nodeName: 'DIV', tagName: 'DIV', namespaceURI: 'http://www.w3.org/1999/xhtml', ownerDocument: document, textContent: '', ...listeners }
  return { container: container as unknown as Element, view }
}

export type Host = { tag: string; props: Record<string, unknown>; children: Resolved[]; key?: string | null }
export type Resolved = string | Host

export function resolve(node: ReactNode, opaque: ReadonlySet<unknown> = new Set()): Resolved[] {
  if (node === null || node === undefined || typeof node === 'boolean') return []
  if (typeof node === 'string' || typeof node === 'number' || typeof node === 'bigint') return [String(node)]
  if (Array.isArray(node)) return node.flatMap((child: ReactNode) => resolve(child, opaque))
  if (!isValidElement(node)) throw new Error('resolve: a node that is neither text, a list nor an element')
  const { type, props } = node as ReactElement<Record<string, unknown> & { children?: ReactNode }>
  if (typeof type === 'function') {
    const name = (type as { name: string }).name
    if (opaque.has(type) || opaque.has(name)) return [{ tag: name, props, children: [], key: node.key }]
    return resolve((type as (p: typeof props) => ReactNode)(props), opaque)
  }
  if (typeof type === 'string') return [{ tag: type, props, children: resolve(props.children, opaque) }]
  return resolve(props.children, opaque)
}

export const textOf = (node: Resolved): string => (typeof node === 'string' ? node : node.children.map(textOf).join(''))

/** Every node of the tree whose tag is `tag`. */
export function nodesIn(nodes: readonly Resolved[], tag: string): Host[] {
  return nodes.flatMap((n) => (typeof n === 'string' ? [] : [...(n.tag === tag ? [n] : []), ...nodesIn(n.children, tag)]))
}

/** The one button whose words are `text`; throws when there is none or more than one. */
export function buttonNamed(nodes: readonly Resolved[], text: string): Host {
  const found = nodesIn(nodes, 'button').filter((b) => textOf(b) === text)
  if (found.length !== 1) throw new Error(`expected one "${text}" button, found ${found.length}`)
  return found[0] as Host
}

export function click(node: Host): void {
  const onClick = node.props.onClick
  if (typeof onClick !== 'function') throw new Error(`${node.tag} has no onClick`)
  ;(onClick as () => void)()
}
