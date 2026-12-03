import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { chromium, expect } from '@playwright/test'

const baseURL = process.env.RELAY_WEB_URL
const email = process.env.RELAY_ADMIN_EMAIL
const password = process.env.RELAY_ADMIN_PASSWORD
const expectedRequestId = process.env.RELAY_TEST_REQUEST_ID
if (!baseURL || !email || !password)
  throw new Error('Set RELAY_WEB_URL, RELAY_ADMIN_EMAIL and RELAY_ADMIN_PASSWORD.')
const browser = await chromium.launch({
  executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || undefined,
})
const context = await browser.newContext({
  baseURL,
  locale: 'zh-CN',
  viewport: { width: 1360, height: 850 },
})
const page = await context.newPage()
const pageErrors = []
page.on('pageerror', (e) => pageErrors.push(e.message))
const modelName = `ui-smoke-${randomUUID()}`
let createdId

async function fillSecret(field, value) {
  try {
    await field.fill(value)
  } catch {
    throw new Error('Could not fill a protected field in the browser test.')
  }
}

async function verifyInviteRegistration() {
  await page.getByRole('button', { name: '生成邀请码', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '一次性邀请码' })
  await expect(dialog).toBeVisible()
  const code = await dialog.locator('code').innerText()
  assert.ok(code.length > 0, 'Invitation generation returned an empty code')
  await expect(dialog.getByRole('button', { name: '复制邀请码' })).toBeVisible()
  await dialog.getByRole('button', { name: '完成' }).click()
  const guest = await browser.newContext({ baseURL, locale: 'zh-CN' })
  try {
    const guestPage = await guest.newPage()
    guestPage.on('pageerror', (e) => pageErrors.push(e.message))
    await guestPage.goto('/')
    await expect(guestPage.getByRole('main')).toHaveText(/^登录\s*注册$/)
    await guestPage.getByRole('button', { name: '注册', exact: true }).click()
    await expect(guestPage.locator('form input')).toHaveCount(4)
    await expect(guestPage.locator('form input:required')).toHaveCount(3)
    const guestEmail = `ui-invite-${randomUUID()}@example.invalid`
    const name = `访客-${randomUUID().slice(0, 8)}`
    await guestPage.getByLabel('邮箱').fill(guestEmail)
    await guestPage.getByLabel('显示名称（选填）').fill(name)
    await fillSecret(guestPage.getByLabel('密码', { exact: true }), `Test!${randomUUID()}`)
    await guestPage.getByLabel('邀请码', { exact: true }).fill(`invalid-test-${randomUUID()}`)
    const invalid = guestPage.waitForResponse(r => r.url().endsWith('/api/auth/register') && r.request().method() === 'POST')
    await guestPage.getByRole('button', { name: '注册', exact: true }).click()
    const rejected = await invalid
    assert.equal(rejected.status(), 400)
    assert.equal((await rejected.json()).error?.code, 'invalid_invite')
    await expect(guestPage.locator('form').getByRole('alert')).toHaveText('邀请码无效或已使用')
    await expect(guestPage.getByLabel('邮箱')).toHaveValue(guestEmail)
    await fillSecret(guestPage.getByLabel('邀请码', { exact: true }), code)
    await guestPage.getByRole('button', { name: '注册', exact: true }).click()
    await expect(guestPage.getByRole('heading', { name: '团体总览' })).toBeVisible()
    await guestPage.getByRole('navigation').getByRole('link', { name: '成员与密钥' }).click()
    await expect(guestPage.getByRole('heading', { name: '团队目录' })).toBeVisible()
    await expect(guestPage.getByRole('button', { name: '生成邀请码' })).toHaveCount(0)
    await expect(guestPage.getByRole('cell', { name, exact: true })).toBeVisible()
    const directory = (await (await guest.request.get('/api/members')).json()).items
    assert.ok(directory.length > 1 && directory.every(m => !Object.hasOwn(m, 'email')), 'Directory must omit login emails')
    await expect(guestPage.getByRole('table')).not.toContainText(email)
    await guestPage.getByRole('button', { name: '我的资料' }).click()
    await expect(guestPage.getByLabel('登录邮箱')).toHaveValue(guestEmail)
    const renamed = `${name}-新`
    await guestPage.getByLabel('显示名称', { exact: true }).fill(renamed)
    await guestPage.getByRole('button', { name: '保存名称' }).click()
    await expect(guestPage.locator('.profile b')).toHaveText(renamed)
    const me = await (await guest.request.get('/api/auth/me')).json()
    assert.ok(me.name === renamed && me.email === guestEmail, 'Profile must retain login email after rename')
    await guestPage.getByRole('button', { name: '团队成员' }).click()
    await expect(guestPage.getByRole('cell', { name: renamed, exact: true })).toBeVisible()
    const denied = await guest.request.post('/api/invitations', {data: {}})
    assert.equal(denied.status(), 403, 'Invitation generation must require an admin')
  } finally {
    await guest.close()
  }
}

async function verifySecretHeaders() {
  const name = `ui-pool-${randomUUID()}`
  const header = 'X-Ui-Token'
  const first = randomUUID()
  const second = randomUUID()
  let id
  const dialog = page.getByRole('dialog')
  const edit = page.getByRole('button', { name: `编辑站点 ${name}`, exact: true })
  async function save() {
    const path = id ? `/api/pools/${id}` : '/api/pools'
    const method = id ? 'PATCH' : 'POST'
    const saved = page.waitForResponse(r => new URL(r.url()).pathname === path && r.request().method() === method)
    await dialog.getByRole('button', { name: '保存站点' }).click()
    const response = await saved
    assert.ok(response.ok(), `Save pool HTTP ${response.status()}`)
    const result = await response.json()
    id = result.id
    await expect(dialog).toHaveCount(0)
    const read = await context.request.get('/api/pools?size=100')
    assert.ok(read.ok(), `Read pool HTTP ${read.status()}`)
    const data = (await read.json()).items.find(p => p.id === id)
    assert.ok(data, 'Saved pool was missing from the directory')
    for (const row of [result, data]) {
      const encoded = JSON.stringify(row)
      assert.ok(!encoded.includes(first) && !encoded.includes(second), 'Pool response exposed a sensitive value')
      assert.ok(!Object.hasOwn(row, 'secret_headers') && !Object.hasOwn(row, 'secret_headers_enc'), 'Pool response exposed write-only storage')
    }
    return data
  }
  try {
    await page.getByRole('button', { name: '添加站点' }).click()
    await dialog.getByLabel('站点名称').fill(name)
    await dialog.getByLabel('上游 Base URL').fill(`http://mock:8000/${name}`)
    await dialog.getByRole('button', { name: '添加敏感请求头' }).click()
    await dialog.getByLabel('敏感请求头名称').fill(header)
    await fillSecret(dialog.getByLabel('敏感请求头值'), first)
    assert.deepEqual((await save()).secret_header_names, [header])
    await edit.click()
    const replacement = dialog.getByLabel(`替换 ${header} 的值`)
    assert.ok((await replacement.inputValue()).length === 0, 'Stored sensitive value was pre-filled')
    assert.deepEqual((await save()).secret_header_names, [header])
    await edit.click()
    await fillSecret(replacement, second)
    assert.deepEqual((await save()).secret_header_names, [header])
    await edit.click()
    assert.ok((await replacement.inputValue()).length === 0, 'Replacement value was pre-filled')
    await dialog.getByRole('button', { name: `删除敏感请求头 ${header}`, exact: true }).click()
    assert.deepEqual((await save()).secret_header_names, [])
  } finally {
    if (id) await context.request.delete(`/api/pools/${encodeURIComponent(id)}`)
  }
}

try {
  await page.goto('/')
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.getByLabel('邮箱').fill(email)
  await fillSecret(page.getByLabel('密码', { exact: true }), password)
  await page.locator('form').getByRole('button', { name: '登录', exact: true }).click()
  await expect(page.getByRole('heading', { name: '团体总览' })).toBeVisible()
  await expect(page.locator('.metrics')).toBeVisible()
  await expect(page.getByText('数据库已保存', { exact: false })).toBeVisible()
  await expect(page.getByText('在线网关已应用', { exact: false })).toBeVisible()
  await expect(page.getByRole('columnheader', { name: '最近心跳' })).toBeVisible()
  await expect(page.getByRole('columnheader', { name: '配置 ACK' })).toBeVisible()
  await expect(page.getByRole('heading', { name: '运行状态变更' })).toBeVisible()
  for (const name of ['资源池', '成员与密钥', '请求记录', '接入说明', '模型目录']) {
    await page.getByRole('navigation').getByRole('link', { name, exact: true }).click()
    await expect(page.getByRole('heading', { name, exact: true })).toBeVisible()
    await expect(page.getByRole('status')).toHaveCount(0)
    await expect(page.getByRole('alert')).toHaveCount(0)
    if (name === '资源池') await verifySecretHeaders()
    if (name === '成员与密钥') await verifyInviteRegistration()
    if (name === '请求记录' && expectedRequestId) {
      await page.getByLabel('按请求 ID 查看').fill(expectedRequestId)
      await page.getByRole('button', { name: '查找请求' }).click()
      const dialog = page.getByRole('dialog', { name: '请求详情' })
      for (const [label, value] of [['Relay 请求 ID', expectedRequestId], ['上游请求 ID', 'up-test'], ['用量来源', '上游实报']]) {
        const field = dialog.locator('dl > div').filter({ has: page.getByText(label, { exact: true }) })
        await expect(field.locator('dd')).toHaveText(value)
      }
      await page.keyboard.press('Escape')
      await expect(dialog).toHaveCount(0)
      console.log('Gateway request, upstream request ID and reported token source verified in the console.')
    }
  }
  await page.getByRole('button', { name: '添加模型' }).click()
  await page.getByLabel('统一模型名称').fill(modelName)
  const created = page.waitForResponse(
    (r) => r.url().endsWith('/api/models') && r.request().method() === 'POST',
  )
  await page.getByRole('button', { name: '保存模型' }).click()
  const response = await created
  assert.ok(response.ok(), `Create model HTTP ${response.status()}`)
  createdId = (await response.json()).id
  assert.ok(createdId)
  const newModel = page.getByRole('row').filter({ has: page.getByRole('button', { name: modelName, exact: true }) })
  await expect(newModel).toContainText('未发布')
  await expect(newModel).toContainText('无启用账号')
  await page.getByRole('button', { name: `编辑模型 ${modelName}`, exact: true }).click()
  await page.getByLabel('统一模型名称').fill(`${modelName}-edited`)
  await page.getByRole('button', { name: '保存模型' }).click()
  await expect(page.getByRole('button', { name: `${modelName}-edited`, exact: true })).toBeVisible()
  await page.getByRole('button', { name: `删除模型 ${modelName}-edited`, exact: true }).click()
  await page.getByRole('button', { name: '确认', exact: true }).click()
  await expect(page.getByRole('button', { name: `${modelName}-edited`, exact: true })).toHaveCount(0)
  createdId = undefined
  await page.setViewportSize({ width: 390, height: 844 })
  for (const name of ['团体总览', '请求记录', '成员与密钥']) {
    await page.getByRole('button', { name: '打开导航' }).click()
    await page.getByRole('navigation').getByRole('link', { name, exact: true }).click()
    await expect(page.getByRole('heading', { name, exact: true })).toBeVisible()
    assert.ok(
      await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1),
      `Mobile overflow on ${name}`,
    )
  }
  assert.deepEqual(pageErrors, [])
  console.log(
    'Compose browser checks passed: sign-in, invitations, member privacy and profile, heartbeats, write-only pool headers, six routes, model catalog and mobile layout.',
  )
} finally {
  try {
    if (createdId) await context.request.delete(`/api/models/${encodeURIComponent(createdId)}`)
  } finally {
    await browser.close()
  }
}
