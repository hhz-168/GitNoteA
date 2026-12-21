/**
 * `@webnote/editor` 的文案：工具列按鈕、輸入提示。
 *
 * 快捷鍵（Ctrl+B 等）寫在文案的 `{shortcut}` 佔位符裡，讓不同語系可以自己決定
 * 要不要調整括號與間距（英文用 `Bold (Ctrl+B)`，中文用「粗體 (Ctrl+B)」）。
 */
export const editorEn = {
  'editor.heading1': 'Heading 1',
  'editor.heading2': 'Heading 2',
  'editor.heading3': 'Heading 3',
  'editor.bold': 'Bold',
  'editor.italic': 'Italic',
  'editor.strike': 'Strikethrough',
  'editor.inlineCode': 'Inline code',
  'editor.bulletList': 'Bullet list',
  'editor.orderedList': 'Numbered list',
  'editor.taskList': 'Task list',
  'editor.blockquote': 'Blockquote',
  'editor.codeBlock': 'Code block',
  'editor.table': 'Insert table',
  'editor.divider': 'Divider',
  'editor.undo': 'Undo',
  'editor.redo': 'Redo',
  'editor.undoShortcut': 'Undo ({shortcut})',
  'editor.redoShortcut': 'Redo ({shortcut})',
  'editor.boldShortcut': 'Bold ({shortcut})',
  'editor.italicShortcut': 'Italic ({shortcut})',

  'editor.insertAttachment': 'Insert image/attachment',
  'editor.insertAttachmentHint': 'Insert an image or attachment (you can also paste a screenshot with Ctrl+V)',
  'editor.insertSourceTitle': 'Add to note',
  'editor.takePhoto': 'Take photo',
  'editor.chooseFromGallery': 'Choose from gallery',
  'editor.chooseFile': 'Choose file',
  'editor.uploading': 'Uploading…',
  'editor.moreFormats': 'More formats',
  'editor.closeMore': 'Close more formats',
  'editor.uploadAttachment': 'Upload attachment',
  'editor.markdownSource': 'Markdown source mode (edit the raw `.md` text directly)',
  'editor.wysiwyg': 'WYSIWYG',
  'editor.source': 'Source',

  'editor.search.prev': 'Previous match',
  'editor.search.next': 'Next match',
  'editor.search.close': 'Close search navigation',
  'editor.search.counter': '{current} / {total}',
  'editor.search.none': 'No matches in this note',

  'editor.placeholder': 'Start writing — paste a screenshot with Ctrl+V or drop a file here…',
  'editor.rawPlaceholder': 'Type raw Markdown here…',
  'editor.notImage': 'Not an image'
} as const

export type EditorKey = keyof typeof editorEn

export const editorZh: Record<EditorKey, string> = {
  'editor.heading1': '標題 1',
  'editor.heading2': '標題 2',
  'editor.heading3': '標題 3',
  'editor.bold': '粗體',
  'editor.italic': '斜體',
  'editor.strike': '刪除線',
  'editor.inlineCode': '行內程式碼',
  'editor.bulletList': '項目清單',
  'editor.orderedList': '編號清單',
  'editor.taskList': '待辦清單',
  'editor.blockquote': '引用區塊',
  'editor.codeBlock': '程式碼區塊',
  'editor.table': '插入表格',
  'editor.divider': '分隔線',
  'editor.undo': '復原',
  'editor.redo': '重做',
  'editor.undoShortcut': '復原 ({shortcut})',
  'editor.redoShortcut': '重做 ({shortcut})',
  'editor.boldShortcut': '粗體 ({shortcut})',
  'editor.italicShortcut': '斜體 ({shortcut})',

  'editor.insertAttachment': '插入圖片/附件',
  'editor.insertAttachmentHint': '插入圖片或附件（亦可直接 Ctrl+V 貼上截圖）',
  'editor.insertSourceTitle': '加入筆記',
  'editor.takePhoto': '拍照',
  'editor.chooseFromGallery': '從相簿選擇',
  'editor.chooseFile': '選擇檔案',
  'editor.uploading': '上傳中…',
  'editor.moreFormats': '更多格式',
  'editor.closeMore': '關閉更多格式',
  'editor.uploadAttachment': '上傳附件',
  'editor.markdownSource': 'Markdown 原始碼模式（直接編輯純文字 `.md` 內容）',
  'editor.wysiwyg': '所見即所得',
  'editor.source': '原始碼',

  'editor.search.prev': '上一個符合',
  'editor.search.next': '下一個符合',
  'editor.search.close': '關閉搜尋導覽',
  'editor.search.counter': '{current} / {total}',
  'editor.search.none': '本筆記沒有符合項',

  'editor.placeholder': '開始撰寫筆記內容，可直接 Ctrl+V 貼上截圖或拖入檔案…',
  'editor.rawPlaceholder': '在此輸入原始 Markdown…',
  'editor.notImage': '不是圖片'
}
