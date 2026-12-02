import assert from 'node:assert/strict'
import {randomBytes, randomUUID} from 'node:crypto'
import {mkdir} from 'node:fs/promises'
import path from 'node:path'
import {fileURLToPath} from 'node:url'
import {setTimeout as delay} from 'node:timers/promises'
import {chromium} from 'playwright'

const root = fileURLToPath(new URL('../../', import.meta.url))
try { process.loadEnvFile(path.join(root, '.env')) } catch (error) { if (error.code !== 'ENOENT') throw error }
const base = new URL(process.env.RELAY_UI_URL || `http://127.0.0.1:${process.env.RELAY_PORT || 18740}`)
const captureDir = process.env.RELAY_SCREENSHOT_DIR
const adminEmail = process.env.ADMIN_EMAIL
const adminPassword = process.env.ADMIN_PASSWORD
const runId = randomUUID().slice(0, 12)
const email = `console-${runId}@example.test`
const password = randomBytes(24).toString('base64url')
const faults = []
const redactions = new Set([password, adminPassword].filter(Boolean))
let stage = 'initialization'

function event(page, method, pathname, params = {}) {
  return page.waitForResponse(response => {
    const url = new URL(response.url())
    return response.request().method() === method && url.origin === base.origin && url.pathname === pathname &&
      Object.entries(params).every(([key, value]) => url.searchParams.get(key) === value)
  })
}

function observe(page) {
  page.setDefaultTimeout(12_000)
  page.on('pageerror', error => faults.push(`Browser exception: ${error.name}: ${error.message}`))
  page.on('response', response => {
    if (response.status() >= 400) faults.push(`HTTP ${response.status()} ${new URL(response.url()).pathname}`)
  })
}

async function action(page, method, pathname, fn, params) {
  const [response] = await Promise.all([event(page, method, pathname, params), fn()])
  assert.ok(response.ok(), `${method} ${pathname} returned HTTP ${response.status()}`)
  return response.status() === 204 ? null : response.json()
}

async function route(page, title, mobile = false) {
  if (mobile) await page.getByRole('button', {name: '打开导航'}).click()
  await page.getByRole('navigation').getByRole('link', {name: title, exact: true}).click()
  await page.getByRole('heading', {name: title, level: 1, exact: true}).waitFor()
  if (mobile) await page.locator('aside.open').waitFor({state: 'hidden'})
}

async function login(page, account, pass) {
  await page.goto(base.href)
  await page.getByLabel('邮箱', {exact: true}).fill(account)
  await page.getByLabel('密码', {exact: true}).fill(pass)
  await action(page, 'POST', '/api/auth/login', () => page.getByRole('button', {name: '登录', exact: true}).click())
  await page.getByRole('heading', {name: '账户概览'}).waitFor()
}

function button(area, name) { return area.getByRole('button', {name, exact: true}) }
function dialog(page, name) { return page.getByRole('dialog', {name, exact: true}) }
function rows(area) { return area.locator('tr.el-table__row') }
async function closeDialog(area) { await area.locator('.el-dialog__headerbtn,.el-drawer__close-btn').click(); await area.waitFor({state: 'hidden'}) }
function field(area, name) { return area.locator('label', {hasText: name}).locator('xpath=following-sibling::*[1]//input') }

async function lookup(page, api, id) {
  await page.getByRole('textbox', {name: '请求 ID', exact: true}).fill(id)
  const timeout = Date.now() + 65_000
  while (Date.now() < timeout) {
    const response = await action(page, 'GET', api, () => button(page, '查询').click(), {requestId: id})
    if (response.items.length === 1 && response.items[0].requestId === id) {
      const row = rows(page).first()
      await row.waitFor()
      await button(row, '查看').click()
      const detail = dialog(page, '记录明细')
      await detail.getByText(id, {exact: true}).waitFor()
      await closeDialog(detail)
      return response.items[0]
    }
    await delay(600)
  }
  throw new Error(`${api} did not display the requested ID before timeout`)
}

async function noOverflow(page) {
  const dimensions = await page.evaluate(() => ({
    viewport: document.documentElement.clientWidth,
    document: document.documentElement.scrollWidth,
    body: document.body.scrollWidth,
  }))
  assert.ok(dimensions.document <= dimensions.viewport + 1 && dimensions.body <= dimensions.viewport + 1,
    `Horizontal overflow ${JSON.stringify(dimensions)}`)
}

async function capture(page, filename) {
  await noOverflow(page)
  await page.getByRole('heading', {name: '账户概览'}).waitFor()
  await page.locator('.el-message:visible').first().waitFor({state: 'hidden'})
  assert.equal(await page.locator('input[type=password]:visible,.secret:visible,[role=dialog]:visible').count(), 0)
  assert.ok(!/(?:rk_|rs_)[\w-]{35,}/.test(await page.locator('body').innerText()), 'Secret unexpectedly visible in overview')
  if (captureDir) {
    await mkdir(captureDir, {recursive: true})
    await page.screenshot({path: path.join(captureDir, filename), animations: 'disabled'})
  }
}

async function navigateToModelRow(page, alias) {
  const row = rows(page).filter({hasText: alias})
  let models = await action(page, 'GET', '/api/admin/models', () => button(page, '刷新').click())
  while (!models.items.some(model => model.alias === alias)) {
    const next = page.locator('.el-pagination .btn-next')
    await next.waitFor()
    assert.ok(await next.isVisible() && await next.isEnabled(), 'New model missing from paginated catalog')
    models = await action(page, 'GET', '/api/admin/models', () => next.click())
  }
  await row.waitFor()
  return row
}

async function personal(page) {
  stage = 'registering from desktop'
  await page.goto(base.href)
  await button(page, '注册新账户').click()
  await page.getByLabel('邮箱', {exact: true}).fill(email)
  await page.getByLabel('密码', {exact: true}).fill(password)
  const registration = await action(page, 'POST', '/api/auth/register', () => button(page, '注册').click())
  redactions.add(registration.token)
  const owner = registration.user.id
  await page.getByRole('heading', {name: '账户概览'}).waitFor()
  await page.locator('.metric.featured strong').filter({hasText: /[\d]/}).waitFor()
  const initial = Number((await page.locator('.metric.featured strong').innerText()).replaceAll(',', ''))

  stage = 'creating and consuming one-time API key'
  await route(page, 'API Keys')
  await button(page, '创建密钥').click()
  const create = dialog(page, '创建 API Key')
  await field(create, '密钥名称').fill('Console smoke')
  await field(create, '项目标识').fill('ui-smoke')
  const saved = await action(page, 'POST', '/api/keys', () => button(create, '创建密钥').click())
  redactions.add(saved.secret)
  const reveal = dialog(page, '新密钥')
  const secret = (await reveal.locator('.secret').innerText()).trim()
  assert.ok(secret === saved.secret && secret.startsWith('rk_'), 'One-time gateway key did not match the created resource')
  await closeDialog(reveal)
  assert.ok(!(await page.locator('body').innerText()).includes(secret), 'Secret still visible after closing its dialog')
  await rows(page).filter({hasText: 'Console smoke'}).getByText('已同步', {exact: true}).waitFor()
  const ping = await page.request.post(new URL('/v1/chat/completions', base).href, {
    headers: {Authorization: `Bearer ${secret}`},
    data: {model: 'relay-chat', messages: [{role: 'user', content: 'ping'}]},
  })
  assert.equal(ping.status(), 200, 'Gateway ping HTTP status')
  const reply = await ping.json(), id = ping.headers()['x-request-id']
  assert.match(id, /^[a-f\d-]{36}$/i)
  assert.equal(reply.choices[0].message.content, 'Echo: ping')
  assert.deepEqual([reply.usage.prompt_tokens, reply.usage.completion_tokens, reply.usage.total_tokens], [4, 10, 14])

  stage = 'finding gateway request, its charge, and the UTC invoice'
  await route(page, '调用记录')
  const usage = await lookup(page, '/api/usage', id)
  assert.deepEqual([usage.status, usage.usageStatus, usage.inputTokens, usage.outputTokens], ['SUCCESS', 'REPORTED', 4, 10])
  await route(page, '消费明细')
  const settled = await lookup(page, '/api/settlements', id)
  assert.equal(settled.status, 'SETTLED')
  const cost = Number(((4 * Number(settled.inputPrice) + 10 * Number(settled.outputPrice)) / 1000).toFixed(6))
  assert.equal(Number(settled.amount), cost)
  const month = usage.startedAt.slice(0, 7)
  await route(page, '历史账单')
  await page.getByLabel('筛选月份').fill(month)
  const bills = await action(page, 'GET', '/api/bills', () => button(page, '查询').click(), {month})
  assert.equal(bills.items.length, 1)
  assert.deepEqual([bills.items[0].userId, bills.items[0].month, Number(bills.items[0].amount)], [owner, month, cost])
  await rows(page).getByText(month, {exact: true}).waitFor()

  stage = 'updating profile and capturing desktop overview'
  await page.getByTitle('编辑个人资料').click()
  const profile = dialog(page, '个人资料')
  await field(profile, '显示名称').fill('Relay 验收账户')
  await action(page, 'PUT', '/api/me', () => button(profile, '保存').click())
  await profile.waitFor({state: 'hidden'})
  await page.getByTitle('编辑个人资料').filter({hasText: 'Relay 验收账户'}).waitFor()
  await route(page, '账户概览')
  await page.locator('.metric strong').filter({hasText: /^14$/}).waitFor()
  assert.equal(Number((await page.locator('.metric.featured strong').innerText()).replaceAll(',', '')), Number((initial - cost).toFixed(6)))
  await capture(page, '控制台-桌面.png')
  await action(page, 'POST', '/api/auth/logout', () => button(page, '退出登录').click())
  await page.getByRole('heading', {name: '登录控制台'}).waitFor()
  return {owner, id, cost, initial}
}

async function operations(page, account) {
  stage = 'adjusting credits and inspecting administrator ledger and audit'
  await login(page, adminEmail, adminPassword)
  await route(page, '用户与额度')
  const row = rows(page).filter({hasText: email}), reason = `UI verification ${runId}`
  await button(row, '调整额度').click()
  const adjustment = dialog(page, '调整虚拟额度')
  await field(adjustment, '变动 Credits').fill('7.25')
  await field(adjustment, '调整原因').fill(reason)
  const balance = await action(page, 'POST', `/api/admin/users/${account.owner}/credits`, () => button(adjustment, '记录调整').click())
  assert.equal(Number(balance.balance), Number((account.initial - account.cost + 7.25).toFixed(6)))
  await adjustment.waitFor({state: 'hidden'})
  await route(page, '平台流水')
  await page.getByRole('textbox', {name: '用户 ID'}).fill(String(account.owner))
  const ledger = await action(page, 'GET', '/api/admin/ledger', () => button(page, '查询').click(), {userId: String(account.owner)})
  assert.ok(ledger.items.some(entry => entry.requestId === account.id && Number(entry.amount) === -account.cost))
  await rows(page).filter({hasText: reason}).getByText('管理员调整', {exact: true}).waitFor()
  await route(page, '操作审计')
  await rows(page).filter({hasText: reason}).getByText('ADJUST_CREDITS', {exact: true}).waitFor()

  stage = 'creating independent catalog model, repricing it, and unloading it'
  await route(page, '模型与定价')
  await button(page, '添加模型').click()
  const editor = dialog(page, '添加模型'), alias = `ui-${runId}`
  await field(editor, '显示名称').fill(`UI ${runId}`)
  await field(editor, '网关模型标识').fill(alias)
  await field(editor, '目录标识').fill(`ui:${runId}`)
  await field(editor, '输入价格').fill('1.25')
  await field(editor, '输出价格').fill('2.5')
  const model = await action(page, 'POST', '/api/admin/models', () => button(editor, '保存').click())
  await editor.waitFor({state: 'hidden'})
  const modelRow = await navigateToModelRow(page, alias)
  await button(modelRow, '定价').click()
  const reprice = dialog(page, '发布新价格')
  await field(reprice, '输入价格').fill('1.75')
  await field(reprice, '输出价格').fill('3.5')
  await action(page, 'POST', `/api/admin/models/${model.id}/prices`, () => button(reprice, '保存').click())
  await reprice.waitFor({state: 'hidden'})
  const prices = await action(page, 'GET', `/api/admin/models/${model.id}/prices`, () => button(modelRow, '详情').click())
  assert.deepEqual(prices.items.map(p => [Number(p.inputPrice), Number(p.outputPrice)]), [[1.75, 3.5], [1.25, 2.5]])
  const details = dialog(page, '模型详情')
  await rows(details).getByText('1.75', {exact: true}).waitFor()
  await rows(details).getByText('1.25', {exact: true}).waitFor()
  await closeDialog(details)
  await button(modelRow, '下架').click()
  await action(page, 'PUT', `/api/admin/models/${model.id}`, () => button(page, '确认').click())
  await button(modelRow, '上架').waitFor()

  stage = 'observing the collector and both RabbitMQ queues'
  const pipeline = await action(page, 'GET', '/api/admin/pipeline', () => route(page, '采集与消息'))
  assert.ok(pipeline.cursor > 0 && !pipeline.lastCollectionError)
  for (const name of ['relay.usage.billing', 'relay.usage.analytics']) {
    const queue = pipeline.queues.find(item => item.queue === name)
    assert.ok(queue && Number.isInteger(queue.ready) && Number.isInteger(queue.deadLetterReady) && !queue.error)
    assert.ok(queue.lastSuccessAt && Number.isFinite(Date.parse(queue.lastSuccessAt)))
    await rows(page).getByText(name, {exact: true}).waitFor()
  }
  await action(page, 'POST', '/api/auth/logout', () => button(page, '退出登录').click())
}

async function mobile(page, account) {
  stage = 'checking 390px navigation, table boundaries, and mobile overview'
  await login(page, email, password)
  await page.locator('.metric strong').filter({hasText: /^14$/}).waitFor()
  assert.equal(Number((await page.locator('.metric.featured strong').innerText()).replaceAll(',', '')),
    Number((account.initial - account.cost + 7.25).toFixed(6)))
  assert.equal(await page.evaluate(() => document.documentElement.clientWidth), 390)
  await capture(page, '控制台-移动.png')
  for (const title of ['API Keys', '调用记录', '消费明细', '历史账单', '账户概览']) {
    await route(page, title, true)
    await page.locator('.el-loading-mask:visible').first().waitFor({state: 'hidden'})
    await noOverflow(page)
  }
}

let browser
try {
  assert.ok(adminEmail && adminPassword, 'Supply ADMIN_EMAIL and ADMIN_PASSWORD or initialize the project .env')
  browser = await chromium.launch({executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE || undefined})
  const desktop = await browser.newContext({viewport: {width: 1440, height: 920}, locale: 'zh-CN', timezoneId: 'UTC'})
  const page = await desktop.newPage()
  observe(page)
  const account = await personal(page)
  await operations(page, account)
  const phone = await browser.newContext({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true, locale: 'zh-CN', timezoneId: 'UTC'})
  const mobilePage = await phone.newPage()
  observe(mobilePage)
  await mobile(mobilePage, account)
  assert.deepEqual(faults, [], 'Browser exceptions or HTTP error responses')
  console.log(`Console smoke passed (desktop and 390px mobile, request ${account.id}, charge ${account.cost} Credits).`)
} catch (error) {
  let message = String(error.message)
  for (const value of redactions) message = message.replaceAll(value, '[redacted]')
  console.error(`Console smoke failed during ${stage}: ${message.replace(/(?:rk_|rs_)[\w-]{15,}/g, '[redacted]')}`)
  process.exitCode = 1
} finally {
  await browser?.close()
}
