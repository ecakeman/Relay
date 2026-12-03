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
try {
  await page.goto('/')
  await page.getByLabel('邮箱').fill(email)
  await page.getByLabel('密码', { exact: true }).fill(password)
  await page.locator('form').getByRole('button', { name: '登录', exact: true }).click()
  await expect(page.getByRole('heading', { name: '团体总览' })).toBeVisible()
  await expect(page.locator('.metrics')).toBeVisible()
  await expect(page.getByText('数据库已保存', { exact: false })).toBeVisible()
  await expect(page.getByRole('heading', { name: '运行状态变更' })).toBeVisible()
  for (const name of ['资源池', '成员与密钥', '请求记录', '接入说明', '模型目录']) {
    await page.getByRole('navigation').getByRole('link', { name, exact: true }).click()
    await expect(page.getByRole('heading', { name, exact: true })).toBeVisible()
    await expect(page.getByRole('status')).toHaveCount(0)
    await expect(page.getByRole('alert')).toHaveCount(0)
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
    'Compose browser checks passed: sign-in, six routes, model CRUD, mobile navigation and layout.',
  )
} finally {
  try {
    if (createdId) await context.request.delete(`/api/models/${encodeURIComponent(createdId)}`)
  } finally {
    await browser.close()
  }
}
