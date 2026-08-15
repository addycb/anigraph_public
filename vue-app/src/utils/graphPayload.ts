import type { GraphData, GraphLink, GraphNode } from '@/types/graph'

interface CompactLookups {
  nt?: string[]
  ng?: string[]
  lt?: string[]
  ct?: string[]
  /** v2: dictionary of link role values, referenced by index */
  rl?: (string | string[])[]
  /** v2: image URL directory prefixes; node images are stored as "<idx>:<basename>" */
  ip?: string[]
}

interface CompactNode {
  i: string
  l: string
  t: number
  m?: string
  g: number
  c?: number
  f?: string | null
  a?: number | null
  y?: number | null
  s?: string | null
  r?: number | null
}

// v1 links carry string node IDs and inline roles; v2 links carry integer
// node-array indexes and an integer index into lookups.rl.
interface CompactLink {
  s: string | number
  t: string | number
  r?: string | string[] | number
  k: number
  c?: number
}

interface CompactGraphData {
  v?: number
  n: CompactNode[]
  l: CompactLink[]
  c: string
  o?: CompactLookups
}

const lookup = (values: string[] | undefined, index: number | undefined): string | undefined => {
  if (index === undefined || !values) return undefined
  return values[index]
}

const isCompactGraphData = (data: unknown): data is CompactGraphData => {
  if (!data || typeof data !== 'object') return false
  return Array.isArray((data as CompactGraphData).n) && Array.isArray((data as CompactGraphData).l)
}

const decodeImage = (value: string | undefined, prefixes: string[] | undefined): string | undefined => {
  if (!value || !prefixes?.length) return value
  const colon = value.indexOf(':')
  if (colon <= 0) return value
  const idx = Number(value.slice(0, colon))
  if (!Number.isInteger(idx) || idx < 0 || idx >= prefixes.length) return value
  return prefixes[idx] + value.slice(colon + 1)
}

export const decodeGraphData = (data: GraphData | CompactGraphData): GraphData => {
  if (!isCompactGraphData(data)) {
    return data as GraphData
  }

  const lookups = data.o
  const nodes: GraphNode[] = data.n.map(node => ({
    id: node.i,
    label: node.l,
    type: (lookup(lookups?.nt, node.t) || 'anime') as GraphNode['type'],
    image: decodeImage(node.m, lookups?.ip),
    group: lookup(lookups?.ng, node.g) || 'other',
    category: lookup(lookups?.ct, node.c),
    format: node.f,
    averageScore: node.a,
    seasonYear: node.y,
    season: node.s,
    franchiseId: node.r,
  }))

  const decodeEndpoint = (value: string | number): string =>
    typeof value === 'number' ? (data.n[value]?.i ?? '') : value

  const decodeRole = (value: string | string[] | number | undefined): string | string[] | undefined =>
    typeof value === 'number' ? lookups?.rl?.[value] : value

  const links: GraphLink[] = data.l.map(link => ({
    source: decodeEndpoint(link.s),
    target: decodeEndpoint(link.t),
    role: decodeRole(link.r),
    type: lookup(lookups?.lt, link.k) || '',
    category: lookup(lookups?.ct, link.c),
  }))

  return {
    nodes,
    links,
    center: data.c,
  }
}
