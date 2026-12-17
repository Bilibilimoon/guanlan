<script setup>
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getJSON, postJSON } from '../api'
import { fmtBytes } from '../fmt'

const { t, locale } = useI18n()
const cfg = ref(null)
const meta = ref(null)
const saved = ref('')

const SAMPLE_CHOICES = [1, 2, 5, 10, 15]
const DB_CHOICES = [5, 10, 15, 30, 60]

onMounted(async () => {
  try { cfg.value = await getJSON('api/config') } catch (e) { /* 忽略 */ }
  try { meta.value = await getJSON('api/meta') } catch (e) { /* 忽略 */ }
  await loadNet()
  if (cfg.value?.authUser) authUser.value = cfg.value.authUser
})

async function save(patch) {
  try {
    cfg.value = await postJSON('api/config', patch)
    saved.value = t('ctrl.saved')
    setTimeout(() => (saved.value = ''), 1500)
  } catch (e) { /* 忽略 */ }
}

function setSample(v) { save({ intervalMs: v * 1000 }) }
function setDb(v) { save({ dbIntervalMs: v * 1000 }) }
function setRetain(k, v) {
  const rd = { ...cfg.value.retainDays, [k]: v }
  save({ retainDays: rd })
}

// 远程访问登录（TCP 直连端口的 HTTP Basic 认证）
const authUser = ref('admin')
const authPass = ref('')
async function saveAuth() {
  if (authPass.value.length < 4) return
  await save({ authEnabled: true, authUser: authUser.value.trim() || 'admin', authPass: authPass.value })
  authPass.value = ''
}
async function disableAuth() {
  await save({ authEnabled: false })
  authPass.value = ''
}

// 局域网直连开关：保存到 meta，重启应用后生效（仅网关入口时关闭该端口）
const netState = ref(null)
const tcpMsg = ref('')
async function loadNet() {
  try { netState.value = await getJSON('api/net') } catch (e) { /* 忽略 */ }
}
async function toggleTcp() {
  if (!netState.value) return
  try {
    netState.value = await postJSON('api/net', { tcpEnabled: !netState.value.tcpEnabled })
    tcpMsg.value = t('set.tcpRestart')
    setTimeout(() => (tcpMsg.value = ''), 4000)
  } catch (e) { /* 忽略 */ }
}

// 磁盘空间保护：剩余空间低于阈值时暂停历史落盘
function setDiskMin(v) {
  const n = Number.isFinite(v) ? Math.max(0, Math.min(100000, v)) : 0
  save({ diskMinGb: n })
}
function setLang(v) {
  locale.value = v
  localStorage.setItem('guanlan.lang', v)
}

// 存储估算
const estimate = computed(() => {
  if (!cfg.value || !meta.value) return null
  const dbMs = cfg.value.dbIntervalMs
  const nMetrics = Math.max((meta.value.metrics || []).length, 30)
  const bytesPerPoint = 34
  const perDayL0 = (86400 / (dbMs / 1000)) * nMetrics * bytesPerPoint
  const rd = cfg.value.retainDays
  return {
    l0: perDayL0 * rd.l0,
    l1: (86400 / 300) * nMetrics * bytesPerPoint * rd.l1,
    l2: (86400 / 3600) * nMetrics * bytesPerPoint * rd.l2,
  }
})
const storage = computed(() => meta.value?.storage)

// 配置导入 / 导出（导入先预览确认，防误导入）
function exportConfig() {
  getJSON('api/config/export').then((d) => {
    const blob = new Blob([JSON.stringify(d, null, 2)], { type: 'application/json' })
    const a = document.createElement('a')
    a.href = URL.createObjectURL(blob)
    a.download = `guanlan-config-${new Date().toISOString().slice(0, 10)}.json`
    a.click()
    URL.revokeObjectURL(a.href)
  }).catch(() => {})
}
const fileInput = ref(null)
const importMsg = ref('')
// 配置导入确认状态
const cfgPending = ref(null) // {file, json}
function pickConfig(ev) {
  const f = ev.target.files?.[0]
  if (!f) return
  const reader = new FileReader()
  reader.onload = () => {
    try {
      const json = JSON.parse(reader.result)
      if (json.app && json.app !== 'guanlan') throw new Error('not guanlan')
      cfgPending.value = { file: f, json }
    } catch (e) {
      importMsg.value = t('set.importFail')
      setTimeout(() => (importMsg.value = ''), 3000)
    }
  }
  reader.readAsText(f)
  ev.target.value = ''
}
async function doImportConfig() {
  const p = cfgPending.value
  cfgPending.value = null
  if (!p) return
  try {
    const res = await postJSON('api/config/import', p.json)
    importMsg.value = t('set.importDone', { n: (res.applied || []).join(', ') })
    cfg.value = await getJSON('api/config')
  } catch (e) {
    importMsg.value = t('set.importFail')
  }
  setTimeout(() => (importMsg.value = ''), 4000)
}
function fmtSize(n) {
  if (n > 1 << 30) return (n / (1 << 30)).toFixed(1) + ' GB'
  if (n > 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MB'
  return Math.max(1, Math.round(n / 1024)) + ' KB'
}

// 历史数据导出：选时间段 → 后台生成（轮询进度）→ 浏览器原生下载
const exportRange = ref('7d')
const exportFrom = ref('')
const exportTo = ref('')
const exportJob = ref(null) // {id,status,stage,done,total,bytes,error}
const exportMsg = ref('')
let exportTimer = null

function toLocalInput(d) {
  const p = (n) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`
}
function initExportWindow() {
  const now = new Date()
  exportTo.value = toLocalInput(now)
  exportFrom.value = toLocalInput(new Date(now.getTime() - 7 * 86400e3))
}
initExportWindow()

function exportWindow() {
  const now = Math.floor(Date.now() / 1000)
  if (exportRange.value === 'all') return { start: 0, end: now }
  if (exportRange.value === 'custom') {
    const s = exportFrom.value ? Math.floor(new Date(exportFrom.value).getTime() / 1000) : 0
    const e = exportTo.value ? Math.floor(new Date(exportTo.value).getTime() / 1000) : now
    return { start: Math.max(0, s || 0), end: Math.min(e || now, now) }
  }
  const hours = exportRange.value === '24h' ? 24 : exportRange.value === '30d' ? 720 : 168
  return { start: now - hours * 3600, end: now }
}

const exportPct = computed(() => {
  const j = exportJob.value
  if (!j) return 0
  if (j.status === 'done') return 100
  if (!j.total) return 0
  return Math.min(99, Math.round((j.done / j.total) * 100))
})
const exportProgressText = computed(() => {
  const j = exportJob.value
  if (!j) return ''
  if (j.status === 'done') return t('set.exportDone', { n: j.done, size: fmtSize(j.bytes) })
  if (j.status === 'error') return t('set.exportFail')
  return t('set.exportProgress', { done: j.done, total: j.total, size: fmtSize(j.bytes) })
})

async function startExport() {
  if (exportJob.value?.status === 'running') return
  exportMsg.value = ''
  const { start, end } = exportWindow()
  if (!(end > start)) {
    exportMsg.value = t('set.exportBadRange')
    setTimeout(() => (exportMsg.value = ''), 4000)
    return
  }
  try {
    const d = await postJSON('api/history/export', { start, end })
    exportJob.value = { id: d.id, status: 'running', done: 0, total: 0, bytes: 0 }
    pollExport()
  } catch (e) {
    exportMsg.value = String(e?.message || '').includes('409') ? t('set.exportBusy') : t('set.exportFail')
    setTimeout(() => (exportMsg.value = ''), 4000)
  }
}
async function pollExport() {
  const id = exportJob.value?.id
  if (!id) return
  try {
    const s = await getJSON(`api/history/export/status?id=${encodeURIComponent(id)}`)
    exportJob.value = s
    if (s.status === 'done') {
      downloadExport(id)
      return
    }
    if (s.status === 'error') return
    exportTimer = setTimeout(pollExport, 800)
  } catch (e) {
    exportTimer = setTimeout(pollExport, 1500)
  }
}
function downloadExport(id) {
  // 原生下载：响应带 Content-Length 且不压缩，浏览器下载栏会显示进度。
  const a = document.createElement('a')
  a.href = `api/history/export/download?id=${encodeURIComponent(id)}`
  a.download = ''
  document.body.appendChild(a)
  a.click()
  document.body.removeChild(a)
  setTimeout(() => { if (exportJob.value?.status === 'done') exportJob.value = null }, 5000)
}
const histFile = ref(null)
const histMsg = ref('')
const histBusy = ref(false)
const histPending = ref(null) // {file, l0, l1, l2, total}
async function pickHistory(ev) {
  const f = ev.target.files?.[0]
  if (!f) return
  histBusy.value = true
  histMsg.value = ''
  try {
    // 第一步：dryRun 校验（是否本机/同配置导出、可解析），不写任何数据
    const r = await fetch('api/history/import?dryRun=1', {
      method: 'POST',
      headers: { 'Content-Type': 'application/octet-stream', 'X-Requested-With': 'guanlan' },
      body: f,
    })
    if (r.ok) {
      histPending.value = { file: f, ...(await r.json()) }
    } else {
      histMsg.value = t('set.histImportFail')
      setTimeout(() => (histMsg.value = ''), 5000)
    }
  } catch (e) {
    histMsg.value = t('set.histImportFail')
    setTimeout(() => (histMsg.value = ''), 5000)
  }
  histBusy.value = false
  ev.target.value = ''
}
async function doImportHistory() {
  const p = histPending.value
  histPending.value = null
  if (!p) return
  histBusy.value = true
  try {
    const r = await fetch('api/history/import', {
      method: 'POST',
      headers: { 'Content-Type': 'application/octet-stream', 'X-Requested-With': 'guanlan' },
      body: p.file,
    })
    if (r.ok) {
      const d = await r.json()
      histMsg.value = t('set.histImportDone', { n: d.totalRows })
      meta.value = await getJSON('api/meta')
    } else {
      histMsg.value = t('set.histImportFail')
    }
  } catch (e) {
    histMsg.value = t('set.histImportFail')
  }
  histBusy.value = false
  setTimeout(() => (histMsg.value = ''), 5000)
}

// 清空历史数据（模态二次确认；可选只删某时间点之前的旧数据）
const showClear = ref(false)
const clearing = ref(false)
const clearDone = ref('')
const clearRange = ref('all')
const CLEAR_RANGES = [
  { key: 'all', days: 0 },
  { key: '1d', days: 1 },
  { key: '7d', days: 7 },
  { key: '30d', days: 30 },
  { key: '90d', days: 90 },
  { key: '180d', days: 180 },
  { key: '365d', days: 365 },
]
const clearBefore = computed(() => {
  const r = CLEAR_RANGES.find((x) => x.key === clearRange.value)
  if (!r || !r.days) return 0
  return Math.floor(Date.now() / 1000) - r.days * 86400
})
const clearDate = computed(() => (clearBefore.value ? new Date(clearBefore.value * 1000).toLocaleString() : ''))
async function doClear() {
  clearing.value = true
  try {
    const before = clearBefore.value
    await postJSON('api/data/clear', before > 0 ? { confirm: 'CLEAR', before } : { confirm: 'CLEAR' })
    meta.value = await getJSON('api/meta')
    clearDone.value = before > 0 ? t('set.clearDoneRange') : t('set.clearDone')
    showClear.value = false
  } catch (e) { /* 忽略 */ }
  clearing.value = false
  setTimeout(() => (clearDone.value = ''), 3000)
}
</script>

<template>
  <div v-if="cfg" class="settings">
    <section class="panel">
      <h3>{{ t('set.collect') }}</h3>
      <div class="row">
        <label>{{ t('ctrl.sampleInterval') }}</label>
        <select class="sel" :value="cfg.intervalMs / 1000" @change="setSample(parseFloat($event.target.value))">
          <option v-for="v in SAMPLE_CHOICES" :key="v" :value="v">{{ v }}s</option>
        </select>
      </div>
      <div class="row">
        <label>{{ t('ctrl.dbInterval') }}</label>
        <select class="sel" :value="cfg.dbIntervalMs / 1000" @change="setDb(parseInt($event.target.value))">
          <option v-for="v in DB_CHOICES" :key="v" :value="v">{{ v }}s</option>
        </select>
      </div>
      <div class="row">
        <label>{{ t('set.lang') }}</label>
        <select class="sel" :value="locale" @change="setLang($event.target.value)">
          <option value="zh">中文</option>
          <option value="en">English</option>
          <option value="ja">日本語</option>
        </select>
        <span v-if="saved" class="ok">{{ saved }}</span>
      </div>
    </section>

    <section class="panel">
      <h3>{{ t('set.retain') }}</h3>
      <div class="row" v-for="k in ['l0', 'l1', 'l2']" :key="k">
        <label>{{ t(`set.retain_${k}`) }}</label>
        <input type="number" min="1" max="3650" class="num" :value="cfg.retainDays[k]"
          @change="setRetain(k, parseInt($event.target.value) || 1)" />
        <span class="unit">{{ t('set.days') }}</span>
      </div>
      <p class="hint">{{ t('set.retainHint') }}</p>
    </section>

    <section class="panel">
      <h3>{{ t('set.tcp') }}</h3>
      <div class="row">
        <label>{{ t('set.tcpStatus') }}</label>
        <b v-if="netState" :class="netState.tcpEnabled ? 'ok' : 'off'">
          {{ netState.tcpEnabled ? t('set.tcpOn') : t('set.tcpOff') }}
        </b>
        <span v-if="netState && netState.tcpPort" class="mono">:{{ netState.tcpPort }}</span>
      </div>
      <div class="row">
        <button v-if="netState" class="btn" @click="toggleTcp">
          {{ netState.tcpEnabled ? t('set.tcpDisable') : t('set.tcpEnable') }}
        </button>
        <span v-if="tcpMsg" class="ok">{{ tcpMsg }}</span>
      </div>
      <p class="hint">{{ t('set.tcpHint') }}</p>
    </section>

    <section class="panel">
      <h3>{{ t('set.auth') }}</h3>
      <div class="row">
        <label>{{ t('set.authStatus') }}</label>
        <b :class="cfg.authEnabled ? 'ok' : 'off'">
          {{ cfg.authEnabled ? t('set.authOn') : t('set.authOff') }}
        </b>
      </div>
      <div class="row">
        <label>{{ t('set.authUser') }}</label>
        <input class="txt" maxlength="32" :value="authUser" @input="authUser = $event.target.value" />
      </div>
      <div class="row">
        <label>{{ t('set.authPass') }}</label>
        <input class="txt" type="password" maxlength="128" :value="authPass"
          :placeholder="cfg.authEnabled ? t('set.authPassKeep') : ''"
          @input="authPass = $event.target.value" />
      </div>
      <div class="row">
        <button class="btn" :disabled="authPass.length < 4" @click="saveAuth">
          {{ cfg.authEnabled ? t('set.authUpdate') : t('set.authEnable') }}
        </button>
        <button v-if="cfg.authEnabled" class="btn ghost" @click="disableAuth">{{ t('set.authDisable') }}</button>
        <span v-if="saved" class="ok">{{ saved }}</span>
      </div>
      <p class="hint">{{ t('set.authHint') }}</p>
    </section>

    <section class="panel">
      <h3>{{ t('set.diskGuard') }}</h3>
      <div class="row">
        <label>{{ t('set.diskMin') }}</label>
        <input type="number" min="0" max="100000" step="0.5" class="num" :value="cfg.diskMinGb"
          @change="setDiskMin(parseFloat($event.target.value) || 0)" />
        <span class="unit">GB</span>
      </div>
      <div class="row">
        <label>{{ t('set.diskFree') }}</label>
        <b>{{ typeof cfg.diskFreeGb === 'number' && cfg.diskFreeGb >= 0 ? cfg.diskFreeGb.toFixed(1) + ' GB' : '—' }}</b>
        <span v-if="cfg.diskPaused" class="warn">{{ t('set.diskPaused') }}</span>
      </div>
      <p class="hint">{{ t('set.diskHint') }}</p>
    </section>

    <section class="panel">
      <h3>{{ t('set.storage') }}</h3>
      <template v-if="storage">
        <div class="row"><label>{{ t('set.dbSize') }}</label><b>{{ fmtBytes(storage.dbBytes || 0) }}</b></div>
        <div class="row"><label>L0 / L1 / L2</label>
          <b class="mono">{{ storage.rows.l0 }} / {{ storage.rows.l1 }} / {{ storage.rows.l2 }} {{ t('set.rows') }}</b></div>
        <template v-if="estimate">
          <div class="row"><label>{{ t('set.estL0') }}</label><b>≈ {{ fmtBytes(estimate.l0) }}</b></div>
          <div class="row"><label>{{ t('set.estL1') }}</label><b>≈ {{ fmtBytes(estimate.l1) }}</b></div>
          <div class="row"><label>{{ t('set.estL2') }}</label><b>≈ {{ fmtBytes(estimate.l2) }}</b></div>
          <p class="hint">{{ t('set.estNote') }}</p>
        </template>
      </template>
      <div class="danger-zone">
        <div class="clear-row">
          <select v-model="clearRange" class="sel">
            <option value="all">{{ t('set.clearRangeAll') }}</option>
            <option value="1d">{{ t('set.clearRange1d') }}</option>
            <option value="7d">{{ t('set.clearRange7d') }}</option>
            <option value="30d">{{ t('set.clearRange30d') }}</option>
            <option value="90d">{{ t('set.clearRange90d') }}</option>
            <option value="180d">{{ t('set.clearRange180d') }}</option>
            <option value="365d">{{ t('set.clearRange365d') }}</option>
          </select>
          <button class="danger-btn" @click="showClear = true">🗑 {{ t('set.clearBtn') }}</button>
        </div>
        <p class="hint">{{ t('set.clearHint') }}</p>
        <span v-if="clearDone" class="ok">{{ clearDone }}</span>
      </div>
    </section>

    <section class="panel">
      <h3>{{ t('set.backup') }}</h3>
      <div class="row">
        <label>{{ t('set.configBackup') }}</label>
        <button class="btn" @click="exportConfig">{{ t('set.export') }}</button>
        <button class="btn" @click="fileInput && fileInput.click()">{{ t('set.import') }}</button>
        <input ref="fileInput" type="file" accept="application/json,.json" style="display:none" @change="pickConfig" />
        <span v-if="importMsg" class="ok">{{ importMsg }}</span>
      </div>
      <div class="row">
        <label>{{ t('set.histExport') }}</label>
        <select v-model="exportRange" class="sel">
          <option value="24h">24h</option>
          <option value="7d">7d</option>
          <option value="30d">30d</option>
          <option value="all">{{ t('set.exportAll') }}</option>
          <option value="custom">{{ t('set.exportCustom') }}</option>
        </select>
        <button class="btn" :disabled="exportJob?.status === 'running'" @click="startExport">
          {{ exportJob?.status === 'running' ? t('set.exportBusy') : t('set.histExportBtn') }}</button>
        <button class="btn" :disabled="histBusy" @click="histFile && histFile.click()">{{ t('set.histImportBtn') }}</button>
        <input ref="histFile" type="file" accept=".db,application/octet-stream" style="display:none" @change="pickHistory" />
        <span v-if="histMsg" class="ok">{{ histMsg }}</span>
        <span v-if="exportMsg" class="warn">{{ exportMsg }}</span>
      </div>
      <div v-if="exportRange === 'custom'" class="row">
        <label>{{ t('set.exportFrom') }}</label>
        <input class="txt" type="datetime-local" v-model="exportFrom" />
        <label>{{ t('set.exportTo') }}</label>
        <input class="txt" type="datetime-local" v-model="exportTo" />
      </div>
      <div v-if="exportJob" class="row export-row">
        <div class="track"><div class="bar" :style="{ width: exportPct + '%' }"></div></div>
        <span class="hint">{{ exportProgressText }}</span>
      </div>
      <p class="hint">{{ t('set.exportHint') }}</p>
      <div class="row"><label>{{ t('set.version') }}</label><b class="mono">{{ meta?.version || '-' }}</b></div>
    </section>

    <!-- 配置导入确认模态 -->
    <div v-if="cfgPending" class="modal-mask" @click.self="cfgPending = null">
      <div class="modal">
        <h4>{{ t('set.cfgImpTitle') }}</h4>
        <p>{{ t('set.cfgImpBody', { f: cfgPending.file.name }) }}</p>
        <p class="hint">{{ t('set.cfgImpNote') }}</p>
        <div class="modal-btns">
          <button class="btn" @click="cfgPending = null">{{ t('set.cancel') }}</button>
          <button class="btn" @click="doImportConfig">{{ t('set.cfgImpConfirm') }}</button>
        </div>
      </div>
    </div>

    <!-- 历史导入确认模态 -->
    <div v-if="histPending" class="modal-mask" @click.self="histPending = null">
      <div class="modal">
        <h4>{{ t('set.histImpTitle') }}</h4>
        <p>{{ t('set.histImpBody', { f: histPending.file.name }) }}</p>
        <p class="mono">L0 {{ histPending.l0 }} ｜ L1 {{ histPending.l1 }} ｜ L2 {{ histPending.l2 }}（{{ t('set.rows') }}）</p>
        <p class="warn">{{ t('set.histImpWarn') }}</p>
        <div class="modal-btns">
          <button class="btn" @click="histPending = null">{{ t('set.cancel') }}</button>
          <button class="danger-btn" :disabled="histBusy" @click="doImportHistory">{{ t('set.histImpConfirm') }}</button>
        </div>
      </div>
    </div>

    <!-- 清空确认模态 -->
    <div v-if="showClear" class="modal-mask" @click.self="showClear = false">
      <div class="modal">
        <h4>{{ clearBefore ? t('set.clearTitleRange') : t('set.clearTitle') }}</h4>
        <template v-if="clearBefore">
          <p>{{ t('set.clearBodyRange', { date: clearDate }) }}</p>
          <p class="warn">{{ t('set.clearWarnRange') }}</p>
        </template>
        <template v-else>
          <p>{{ t('set.clearBody') }}</p>
          <p class="warn">{{ t('set.clearWarn') }}</p>
        </template>
        <div class="modal-btns">
          <button class="btn" @click="showClear = false">{{ t('set.cancel') }}</button>
          <button class="danger-btn" :disabled="clearing" @click="doClear">
            {{ clearing ? '…' : (clearBefore ? t('set.clearConfirmRange') : t('set.clearConfirm')) }}</button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.panel { margin-top: 12px; background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 10px 14px; }
.panel h3 { margin: 2px 0 8px; font-size: 13px; color: var(--muted); font-weight: 500; }
.row { display: flex; align-items: center; gap: 12px; padding: 6px 0; font-size: 13px; }
.row > label { flex: none; color: var(--muted); }
.row label { color: var(--muted); }
.unit { color: var(--muted); margin-left: -6px; }
.sel { background: var(--bg); color: var(--text); border: 1px solid var(--border); border-radius: 6px; padding: 3px 10px; font-size: 13px; cursor: pointer; }
.num { background: var(--bg); color: var(--text); border: 1px solid var(--border); border-radius: 6px; padding: 3px 8px; width: 90px; font-size: 13px; }
.txt { background: var(--bg); color: var(--text); border: 1px solid var(--border); border-radius: 6px; padding: 3px 8px; width: 200px; font-size: 13px; }
.btn { background: var(--bg); color: var(--text); border: 1px solid var(--border); border-radius: 6px; padding: 4px 14px; font-size: 13px; cursor: pointer; }
.btn:disabled { opacity: .45; cursor: not-allowed; }
.btn.ghost { color: var(--muted); }
.ok { color: var(--green); font-size: 12px; }
.off { color: var(--muted); font-size: 12px; }
.warn { color: var(--red); font-size: 12px; }
.hint { color: var(--muted); font-size: 12px; margin: 6px 0 0; }
.mono { font-family: ui-monospace, Consolas, monospace; }
.danger-zone { margin-top: 14px; padding-top: 12px; border-top: 1px dashed var(--border); }
.clear-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 8px; }
.danger-btn {
  background: rgba(248, 81, 73, 0.12); color: var(--red);
  border: 1px solid var(--red); border-radius: 6px;
  padding: 6px 16px; font-size: 13px; cursor: pointer; font-weight: 600;
}
.danger-btn:hover { background: rgba(248, 81, 73, 0.25); }
.modal-mask { position: fixed; inset: 0; background: rgba(0,0,0,.55); display: flex; align-items: center; justify-content: center; z-index: 100; }
.modal { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 18px 20px; max-width: 460px; }
.modal h4 { margin: 0 0 8px; font-size: 15px; }
.modal p { font-size: 13px; color: var(--text); }
.modal .warn { color: var(--red); }
.modal-btns { display: flex; justify-content: flex-end; gap: 10px; margin-top: 14px; }
.export-row { gap: 10px; }
.track { flex: 1; height: 6px; background: var(--bg); border: 1px solid var(--border); border-radius: 4px; overflow: hidden; }
.bar { height: 100%; background: var(--green); transition: width .3s; }
</style>
