import { api } from '@/lib/api'
import type {
  BatchCreatePayload,
  SpeedbenchBatchJob,
  SpeedbenchMeta,
  SpeedHistoryPoint,
  TemplateDiffRequest,
  TemplateDiffResult,
  TemplateSummary,
} from './types'

export async function getSpeedbenchMeta(): Promise<SpeedbenchMeta> {
  const res = await api.get<SpeedbenchMeta>('/api/admin/speedbench/meta')
  return res.data
}

export async function createSpeedbenchBatch(
  payload: BatchCreatePayload
): Promise<SpeedbenchBatchJob> {
  const res = await api.post<SpeedbenchBatchJob>(
    '/api/admin/speedbench/batches',
    payload
  )
  return res.data
}

export async function getSpeedbenchBatch(
  batchId: string
): Promise<SpeedbenchBatchJob> {
  const res = await api.get<SpeedbenchBatchJob>(
    `/api/admin/speedbench/batches/${encodeURIComponent(batchId)}`
  )
  return res.data
}

export async function listSpeedbenchBatches(
  limit = 10
): Promise<SpeedbenchBatchJob[]> {
  const res = await api.get<{ batches: SpeedbenchBatchJob[] }>(
    '/api/admin/speedbench/batches',
    { params: { limit } }
  )
  return res.data.batches ?? []
}

export async function cancelSpeedbenchBatch(
  batchId: string
): Promise<SpeedbenchBatchJob> {
  const res = await api.post<SpeedbenchBatchJob>(
    `/api/admin/speedbench/batches/${encodeURIComponent(batchId)}/cancel`
  )
  return res.data
}

export async function getSpeedbenchHistory(
  nodeId: number,
  limit = 30
): Promise<SpeedHistoryPoint[]> {
  const res = await api.get<{ history: SpeedHistoryPoint[] }>(
    '/api/admin/speedbench/history',
    { params: { node_id: nodeId, limit } }
  )
  return res.data.history ?? []
}

export async function getSpeedbenchLatest(): Promise<SpeedHistoryPoint[]> {
  const res = await api.get<{ results: SpeedHistoryPoint[] }>(
    '/api/admin/speedbench/latest'
  )
  return res.data.results ?? []
}

export async function previewTemplateDiff(
  payload: TemplateDiffRequest
): Promise<TemplateDiffResult> {
  const res = await api.post<TemplateDiffResult>(
    '/api/admin/speedbench/template-diff',
    payload
  )
  return res.data
}

export async function listSpeedbenchTemplates(): Promise<TemplateSummary[]> {
  const res = await api.get<{ templates: TemplateSummary[] }>(
    '/api/admin/speedbench/templates'
  )
  return res.data.templates ?? []
}
