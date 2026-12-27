import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { createRequire } from 'node:module'

const require = createRequire(import.meta.url)
const webDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const { parse, compileScript } = require(path.join(webDir, 'node_modules/@vue/compiler-sfc'))
const esbuild = require(path.join(webDir, 'node_modules/esbuild'))

async function loadComponent() {
  const source = fs.readFileSync(path.join(webDir, 'src/Directory.vue'), 'utf8')
  const { descriptor } = parse(source, { filename: 'Directory.vue' })
  const compiled = compileScript(descriptor, { id: 'directory-test' })
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'dir-vue-test-'))
  const entry = path.join(tmpDir, 'component.ts')
  fs.writeFileSync(entry, compiled.content, 'utf8')

  const stubPlugin = {
    name: 'dir-test-stubs',
    setup(build) {
      build.onResolve({ filter: /^\.\/api$/ }, () => ({ path: 'api-stub', namespace: 'stub' }))
      build.onLoad({ filter: /^api-stub$/, namespace: 'stub' }, () => ({
        contents: `
          export const api = (...args) => globalThis.__dirApi.api(...args)
          export const post = (...args) => globalThis.__dirApi.post(...args)
          export const run = (fn, msg) => globalThis.__dirApi.run(fn, msg)
          export const notify = (...args) => globalThis.__dirApi.notify(...args)
          export const query = (p) => '?' + new URLSearchParams(p)
          export const desktopPickDir = async () => ({ canceled: true })
          export const desktopRevealPath = async () => ({ ok: true })
          export const desktopRevokeRoot = async () => ({ ok: true })
          export const desktopState = async () => ({ desktop: true, dynamic_roots: [] })
        `,
        resolveDir: webDir,
      }))
    },
  }
  // 额外处理 platform/icons 的 onLoad（避免与 api-stub 冲突）
  const platformIconsPlugin = {
    name: 'dir-test-extra-stubs',
    setup(build) {
      build.onResolve({ filter: /^virtual:platform$/ }, () => ({ path: 'platform-real', namespace: 'extra' }))
      build.onResolve({ filter: /^\.\/platform$/ }, () => ({ path: 'platform-extra', namespace: 'extra' }))
      build.onResolve({ filter: /^lucide-vue-next$/ }, () => ({ path: 'icons-extra', namespace: 'extra' }))
      build.onLoad({ filter: /.*/, namespace: 'extra' }, (args) => {
        if (args.path === 'platform-extra') {
          return {
            contents: `
              import { ref } from 'vue'
              export const currentPlatform = ref('windows')
              export const isDesktop = ref(true)
              export const dirPlaceholder = () => ''
              export const folderPermissionHint = () => ''
              export const folderNotWritableHint = () => ''
              export const rootBadge = () => ''
            `,
            resolveDir: webDir,
          }
        }
        return { contents: 'export const ArrowUp={}, ExternalLink={}, Folder={}, FolderOpen={}, FolderPlus={}, ShieldOff={}', resolveDir: webDir }
      })
    },
  }
  await esbuild.build({
    entryPoints: [entry],
    bundle: true,
    format: 'esm',
    platform: 'node',
    outfile: path.join(tmpDir, 'bundle.mjs'),
    plugins: [platformIconsPlugin, stubPlugin],
    logLevel: 'silent',
    nodePaths: [path.join(webDir, 'node_modules')],
    loader: { '.ts': 'ts' },
  })
  const mod = await import(pathToFileURL(path.join(tmpDir, 'bundle.mjs')).href)
  fs.rmSync(tmpDir, { recursive: true, force: true })
  return mod.default
}

function setupComponent(comp, modelValue = '') {
  const props = { modelValue }
  const state = comp.setup(props, { expose() {}, emit() {} })
  return state
}

function deferred() {
  let resolve, reject
  const promise = new Promise((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

function installHooks(handlers) {
  globalThis.__dirApi = {
    calls: [],
    api(url) {
      const d = deferred()
      this.calls.push({ kind: 'api', url, d })
      handlers?.api?.(url, this.calls.length - 1, d)
      return d.promise
    },
    post(url, body) {
      const d = deferred()
      this.calls.push({ kind: 'post', url, body, d })
      handlers?.post?.(url, body, d)
      return d.promise
    },
    async run(fn, msg) {
      try { await fn(); if (msg) this.notify(msg); return true } catch (e) { this.notify(e.message, true); return false }
    },
    notify() {},
  }
  return globalThis.__dirApi
}

test('refreshRoots 延迟失败不得清空或覆盖更新的手动顶层浏览结果', async () => {
  const comp = await loadComponent()
  const state = setupComponent(comp)
  const hooks = installHooks({
    api(url, idx, d) {
      if (idx === 0) return // 第一次 refreshRoots 手动控制延迟失败
      d.resolve({ path: '', parent: '', items: [{ name: 'new', path: '/new' }], total: 1 })
    },
  })
  const oldRefresh = state.refreshRoots()
  const manualBrowse = state.browse()
  await manualBrowse
  assert.deepEqual(state.roots.value.map(r => r.path), ['/new'])
  assert.equal(state.listing.value?.path, '')

  hooks.calls[0].d.reject(new Error('较早的根列表请求失败'))
  await oldRefresh
  assert.deepEqual(state.roots.value.map(r => r.path), ['/new'], '延迟失败的 refreshRoots 清空了较新的根列表')
  assert.ok(state.listing.value, '延迟失败的 refreshRoots 关闭了已打开的手动浏览面板')
})

test('较早的 refreshRoots 延迟成功不得覆盖较新的手动顶层浏览结果', async () => {
  const comp = await loadComponent()
  const state = setupComponent(comp)
  const hooks = installHooks({
    api(url, idx, d) {
      if (idx === 0) return
      d.resolve({ path: '', parent: '', items: [{ name: 'new', path: '/new' }], total: 1 })
    },
  })
  const oldRefresh = state.refreshRoots()
  await state.browse()
  hooks.calls[0].d.resolve({ path: '', parent: '', items: [{ name: 'old', path: '/old' }], total: 1 })
  await oldRefresh
  assert.deepEqual(state.roots.value.map(r => r.path), ['/new'])
})

test('probe（测试写入）使用独立序号，不得取消正在进行的子目录浏览', async () => {
  const comp = await loadComponent()
  const state = setupComponent(comp, '/root')
  const hooks = installHooks()
  const browsing = state.browse('/root/sub')
  assert.equal(state.busy.value, true)
  // 在浏览进行中触发独立探测（探测请求很快完成）
  const probing = state.probe('/root')
  hooks.calls[1].d.resolve({ writable: true })
  await probing
  assert.equal(state.busy.value, true, 'probe 完成时不应把仍在进行的浏览的 busy 提前置为 false')

  hooks.calls[0].d.resolve({ path: '/root/sub', parent: '/root', items: [{ name: 'child', path: '/root/sub/child' }], total: 1 })
  await browsing
  assert.equal(state.listing.value?.path, '/root/sub', 'probe 递增 browseSeq 导致进行中的浏览结果被丢弃')
  assert.equal(state.busy.value, false)
})

test('refreshRoots 不应打断进行中的子目录浏览，也不应覆盖子目录面板', async () => {
  const comp = await loadComponent()
  const state = setupComponent(comp)
  const hooks = installHooks()
  const browsing = state.browse('/root/sub')
  assert.equal(state.busy.value, true)
  const refreshing = state.refreshRoots()
  assert.equal(state.busy.value, true, 'refreshRoots 不应重置进行中子目录浏览的 busy')
  hooks.calls[1].d.resolve({ path: '', parent: '', items: [{ name: 'r', path: '/root' }], total: 1 })
  await refreshing
  hooks.calls[0].d.resolve({ path: '/root/sub', parent: '/root', items: [], total: 0 })
  await browsing
  assert.equal(state.listing.value?.path, '/root/sub', 'refreshRoots 递增 browseSeq 导致子目录浏览结果被丢弃')
  assert.equal(state.busy.value, false)
})
