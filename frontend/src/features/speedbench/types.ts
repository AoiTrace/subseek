export type SpeedbenchSource = 'master_local' | 'home_tester'

export type DiffClientFormat =
  | 'clash'
  | 'sing-box'
  | 'surge'
  | 'loon'
  | 'quantumult-x'

export interface WorkbenchNode {
  id: number
  name: string
  protocol?: string
  enabled?: boolean
}

export interface HomeTesterInfo {
  id: number
  name: string
  online: boolean
  last_seen?: string | null
}

export interface SpeedbenchMeta {
  threads_options: number[]
  packet_sizes_mb: number[]
  default_threads: number
  default_packet_mb: number
  default_duration_s: number
  cf_probe_url: string
  cf_samples: number
  active_workers: number
  testers: HomeTesterInfo[]
  nodes: WorkbenchNode[]
  supported_formats: DiffClientFormat[]
}

export interface BatchCreatePayload {
  node_ids: number[]
  source: SpeedbenchSource
  tester_id?: number
  threads: number
  packet_size_mb: number
  duration_sec: number
  latency_only: boolean
  test_url?: string
}

export interface SpeedbenchBatchItem {
  id: number
  batch_id: string
  node_id: number
  node_name: string
  seq: number
  status: 'pending' | 'running' | 'ok' | 'failed' | 'cancelled'
  down_mbps: number
  latency_ms: number
  latency_samples_ms: number[]
  bytes: number
  duration_ms: number
  egress_ip: string
  egress_location: string
  error?: string
  started_at?: string | null
  finished_at?: string | null
}

export interface SpeedbenchBatchJob {
  id: string
  source: SpeedbenchSource
  tester_id: number
  threads: number
  packet_size_mb: number
  duration_sec: number
  latency_only: boolean
  test_url?: string
  status: 'pending' | 'running' | 'completed' | 'cancelled' | 'failed'
  total: number
  completed: number
  succeeded: number
  failed: number
  cancelled: number
  current_node_id: number
  current_node_name: string
  current_mbps: number
  progress_pct: number
  created_by: string
  created_at: string
  updated_at: string
  finished_at?: string | null
  items?: SpeedbenchBatchItem[]
}

export interface SpeedHistoryPoint {
  id: number
  batch_id?: string
  node_id: number
  node_name: string
  source: SpeedbenchSource
  tester_id: number
  threads: number
  packet_size_mb: number
  duration_sec: number
  latency_only: boolean
  down_mbps: number
  latency_ms: number
  latency_samples_ms: number[]
  bytes: number
  duration_ms: number
  egress_ip: string
  egress_location: string
  status: string
  error?: string
  tested_by: string
  created_at: string
}

export interface DiffNodeInput {
  name: string
  type: string
  server: string
  port: number
  uuid?: string
  password?: string
  network?: string
  tls?: boolean
}

export interface TemplateDiffRequest {
  template_id?: number
  template_content?: string
  format: DiffClientFormat
  nodes?: DiffNodeInput[]
  sample_count?: number
  context_lines?: number
}

export interface DiffLine {
  kind: 'equal' | 'insert' | 'delete'
  old_line?: number
  new_line?: number
  content: string
}

export interface DiffHunk {
  old_start: number
  old_count: number
  new_start: number
  new_count: number
  header: string
  lines: DiffLine[]
}

export interface DiffStats {
  added_lines: number
  removed_lines: number
  unchanged_lines: number
  injected_nodes: number
  proxy_group_count: number
  rule_count: number
}

export interface TemplateDiffResult {
  format: DiffClientFormat
  template_content: string
  rendered_content: string
  unified: string
  lines: DiffLine[]
  hunks: DiffHunk[]
  stats: DiffStats
}

export interface TemplateSummary {
  id: number
  name: string
  category: string
  source: string
}
