/**
 * 垃圾桶清單（`trash.*`）。
 */
export const trashEn = {
  'trash.up': 'Up one level',
  'trash.count': '{count} items',
  'trash.emptyTitle': 'Permanently delete everything in the trash',
  'trash.emptyAction': 'Empty',
  'trash.loading': 'Loading the trash…',
  'trash.isEmpty': 'The trash is empty',
  'trash.origin': 'Originally: {path}',
  'trash.restoreTitle': 'Put it back where it was',
  'trash.restore': 'Restore',
  'trash.kind.folder': 'Folder',
  'trash.kind.note': 'Note',
  'trash.kind.image': 'Image',
  'trash.kind.pdf': 'PDF',
  'trash.kind.file': 'File'
} as const

export type TrashKey = keyof typeof trashEn

export const trashZh: Record<TrashKey, string> = {
  'trash.up': '上一層',
  'trash.count': '{count} 項',
  'trash.emptyTitle': '永久刪除垃圾桶中的所有項目',
  'trash.emptyAction': '清空',
  'trash.loading': '讀取垃圾桶...',
  'trash.isEmpty': '垃圾桶是空的',
  'trash.origin': '原位置：{path}',
  'trash.restoreTitle': '放回原位置',
  'trash.restore': '還原',
  'trash.kind.folder': '資料夾',
  'trash.kind.note': '筆記',
  'trash.kind.image': '圖片',
  'trash.kind.pdf': 'PDF',
  'trash.kind.file': '檔案'
}
