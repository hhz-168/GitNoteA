/**
 * 「用本機程式開啟 Office 附件」對話框（`office.*`）。
 */
export const officeEn = {
  'office.lead': 'Choose which program opens this file. Saving the file writes straight back to the attachment.',
  'office.detecting': 'Looking for available programs…',
  'office.nativeOnly': 'Opening with a local program is only available in the desktop app',
  'office.loadFailed': 'Could not list the available programs',
  'office.openFailed': 'Could not open the file',
  'office.onlyDefaultTip': 'No Word / WPS / LibreOffice / ONLYOFFICE found, so the system decides. If it still will not open, install one of those Office suites first.',
  'office.remember': 'Remember this choice (you can clear it in Settings)',
  'office.opening': 'Opening…',
  'office.chooseProgram': 'Choose program…',
  'office.open': 'Open',
  'office.kind.browser': 'Browser',
  'office.kind.app': 'Desktop app',
  'office.kind.chooser': 'Picked by Windows',
  'office.kind.system': 'System',
  'office.editing': 'Editing',
  'office.readOnly': 'Read only',
  'office.autosaveHint': 'Saves back to the attachment a few seconds after you close the window',
  'office.readOnlyPreview': 'Read-only preview',
  'office.close': 'Close',
  'office.loadError': 'The editor failed to load ({code}): {desc}',
  'office.downloadFallback': 'Download the file and open it with a program on your computer'
} as const

export type OfficeKey = keyof typeof officeEn

export const officeZh: Record<OfficeKey, string> = {
  'office.lead': '選擇要用哪個程式開啟這個檔案；編輯後存檔會直接寫回附件。',
  'office.detecting': '正在偵測可用的程式…',
  'office.nativeOnly': '用本機程式開啟只在桌面版提供',
  'office.loadFailed': '無法取得可用的開啟程式',
  'office.openFailed': '開啟失敗',
  'office.onlyDefaultTip': '沒有偵測到 Word／WPS／LibreOffice／ONLYOFFICE，將交給系統決定；若仍無法開啟，請先安裝任一套 Office 軟體。',
  'office.remember': '記住這個選擇（可從設定頁清除）',
  'office.opening': '開啟中…',
  'office.chooseProgram': '選擇程式…',
  'office.open': '開啟',
  'office.kind.browser': '瀏覽器',
  'office.kind.app': '桌面程式',
  'office.kind.chooser': '由 Windows 選擇',
  'office.kind.system': '系統',
  'office.editing': '編輯中',
  'office.readOnly': '唯讀',
  'office.autosaveHint': '關閉視窗後約數秒會自動寫回附件',
  'office.readOnlyPreview': '唯讀預覽',
  'office.close': '關閉',
  'office.loadError': '編輯器載入失敗（{code}）：{desc}',
  'office.downloadFallback': '下載檔案，用電腦上的程式開啟'
}
