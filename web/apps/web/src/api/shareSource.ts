import type { OfficeEditorResponse } from '@webnote/shared-types'
import { webnoteApi, type ShareNoteListQuery } from './client'

/** 分享閱讀的資料通道：public 走 token，shared 走登入後授權的 share id */
export interface ShareSession {
  kind: 'public' | 'shared'
  key: string
}

export function createShareSource(s: ShareSession) {
  const isPublic = s.kind === 'public'
  return {
    meta: () => (isPublic ? webnoteApi.getPublicShareMeta(s.key) : webnoteApi.getSharedMeta(s.key)),
    notebooks: () =>
      isPublic ? webnoteApi.listPublicShareNotebooks(s.key) : webnoteApi.listSharedNotebooks(s.key),
    tags: () => (isPublic ? webnoteApi.listPublicShareTags(s.key) : webnoteApi.listSharedTags(s.key)),
    notes: (opts: ShareNoteListQuery, signal?: AbortSignal) =>
      isPublic
        ? webnoteApi.listPublicShareNotes(s.key, opts, signal)
        : webnoteApi.listSharedNotes(s.key, opts, signal),
    search: (query: string, signal?: AbortSignal) =>
      isPublic
        ? webnoteApi.searchPublicShare(s.key, query, signal)
        : webnoteApi.searchShared(s.key, query, signal),
    note: (path: string, signal?: AbortSignal) =>
      isPublic ? webnoteApi.getPublicShareNote(s.key, path, signal) : webnoteApi.getSharedNote(s.key, path, signal),
    assetUrl: (notePath: string, rel: string, opts?: { download?: boolean; rawText?: boolean }) =>
      isPublic
        ? webnoteApi.buildPublicShareAssetUrl(s.key, notePath, rel, opts)
        : webnoteApi.buildSharedAssetUrl(s.key, notePath, rel, opts),
    thumbnailUrl: (notePath: string) =>
      isPublic
        ? webnoteApi.buildPublicShareNoteThumbnailUrl(s.key, notePath)
        : webnoteApi.buildSharedNoteThumbnailUrl(s.key, notePath),
    officeConfig: (notePath: string, file: string): Promise<OfficeEditorResponse> =>
      isPublic
        ? webnoteApi.getPublicShareOfficeConfig(s.key, notePath, file)
        : webnoteApi.getSharedOfficeConfig(s.key, notePath, file)
  }
}

export type ShareSource = ReturnType<typeof createShareSource>
