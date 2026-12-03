import { expect } from '@playwright/test'
import { test } from './fixture'
import type { Model } from '../src/types'

test('dashboard reports mixed ACKs and mobile routes stay within viewport', async ({ page, api }, info) => {
  api.config.instances.push({ ...api.config.instances[0], instance_id: 'gw-two', boot_id: 'boot-two', version: 5, status: 'rejected', error: '测试配置错误' })
  await page.goto('/')
  await expect(page.getByRole('heading', { name: '团体总览' })).toBeVisible()
  await expect(page.getByText('在线 · 应用失败', { exact: true })).toBeVisible()
  await expect(page.getByText('测试配置错误')).toBeVisible()
  await expect(page.getByRole('img', { name: /图表.*请求.*成功.*上游报错/ })).toBeVisible()
  await page.screenshot({ path: info.outputPath('dashboard-desktop.png') })
  await page.setViewportSize({ width: 390, height: 844 })
  for (const name of ['团体总览', '资源池', '请求记录']) {
    await page.getByRole('button', { name: '打开导航' }).click()
    await page.getByRole('navigation').getByRole('link', { name, exact: true }).click()
    await expect(page.getByRole('heading', { name, exact: true })).toBeVisible()
    await expect(page.locator('aside.open')).toHaveCount(0)
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
  }
  await page.screenshot({ path: info.outputPath('usage-mobile.png') })
})

test('pool hierarchy, account edit, sampled and independently acknowledged states', async ({
  page,
  api,
}) => {
  await page.goto('/pools')
  await expect(page.getByRole('heading', { name: '资源池', exact: true })).toBeVisible()
  await expect(page.getByText('待应用', { exact: true })).toBeVisible()
  await expect(page.getByText('健康', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '北岸站', exact: true }).click()
  await expect(page.getByRole('heading', { name: '北岸站 的账号' })).toBeVisible()
  await expect(page.getByText('冷却中', { exact: true })).toHaveClass(/muted/)
  await expect(page.getByText('采样已过期', { exact: false })).toBeVisible()
  expect(api.calls.find((c) => c.path === '/accounts')?.query.get('pool_id')).toBe('pool-1')
  await page.getByRole('button', { name: '编辑账号 小林的账号' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByLabel('替换上游凭证', { exact: false })).toBeEmpty()
  await dialog.getByLabel('最大并发').fill('6')
  api.config.instances[0].version = 5
  await dialog.getByRole('button', { name: '保存账号' }).click()
  await expect(page.getByText('1 / 6', { exact: true })).toBeVisible()
  await expect(page.getByText('已应用', { exact: true })).toHaveCount(2)
  expect(api.calls.find((c) => c.path === '/accounts/account-1' && c.method === 'PATCH')?.body).toEqual({
    name: '小林的账号',
    max_concurrency: 6,
  })
})

test('cooldown ends at its deadline and waits for a new healthy sample', async ({ page, api }) => {
  const start = Date.parse('2026-12-03T12:00:00Z')
  await page.clock.install({ time: new Date(start - 60_000) })
  await page.clock.pauseAt(new Date(start))
  const sample = {
    ...api.pools[0].runtime!,
    status: 'cooldown' as const,
    cooldown_until: new Date(start + 1500).toISOString(),
    observed_at: new Date(start - 297_000).toISOString(),
  }
  api.pools[0].runtime = sample
  await page.goto('/pools')
  const row = page.getByRole('row').filter({ has: page.getByRole('button', { name: '北岸站', exact: true }) })
  const status = row.getByRole('cell').nth(2)
  const badge = status.locator('.badge')
  await expect(badge).toHaveText('冷却中')
  await page.clock.runFor(1499)
  await expect(badge).toHaveText('冷却中')
  await page.clock.runFor(1)
  await expect(badge).toHaveText('冷却已结束，等待重新确认')
  await expect(badge).toHaveClass(/warn/)

  await page.clock.runFor(1500)
  await expect(status).not.toContainText('采样已过期')
  await page.clock.runFor(1)
  await expect(status).toContainText('采样已过期')
  await expect(badge).toHaveText('冷却已结束，等待重新确认')
  await expect(badge).toHaveClass(/muted/)
  expect(api.calls.filter(call => call.path === '/pools')).toHaveLength(1)

  api.pools[0].runtime = { ...sample, status: 'healthy', observed_at: new Date(start + 3001).toISOString() }
  await page.getByRole('button', { name: '刷新资源池' }).click()
  await expect(badge).toHaveText('健康')
  await expect(badge).toHaveClass(/good/)
  await expect(status).not.toContainText('采样已过期')
})

test('usage filters, server paging, native detail, unknown output and empty results', async ({
  page,
  api,
}) => {
  await page.goto('/usage')
  await page.getByRole('button', { name: '下一页' }).click()
  await expect(page.getByText('req-13', { exact: true })).toBeVisible()
  await page.getByLabel('请求状态', { exact: true }).selectOption('upstream_error')
  await page.getByRole('button', { name: '应用筛选' }).click()
  await page.getByRole('button', { name: '查看请求 req-one', exact: true }).click()
  await expect(page.getByRole('dialog').getByText('stream_error', { exact: false })).toBeVisible()
  await expect(page.getByRole('dialog').getByText('21 / —', { exact: true })).toBeVisible()
  expect(api.calls.some((c) => c.path === '/requests' && c.query.get('page') === '2')).toBe(true)
  expect(api.calls.some((c) => c.path === '/usage' && c.query.get('status') === 'upstream_error')).toBe(
    true,
  )
  await page.keyboard.press('Escape')
  await page.getByLabel('请求状态', { exact: true }).selectOption('rejected')
  await page.getByRole('button', { name: '应用筛选' }).click()
  await expect(page.getByText('当前条件下暂无请求')).toBeVisible()
})

test('key creation displays token once, revocation requires confirmation', async ({ page, api }) => {
  await page.goto('/members?tab=keys')
  await page.getByRole('button', { name: '创建密钥' }).click()
  await page.getByLabel('密钥名称').fill('工作电脑')
  await page.getByRole('dialog').getByRole('button', { name: '创建', exact: true }).click()
  await expect(page.getByRole('dialog').getByText('fixture-only-secret')).toBeVisible()
  await page.getByRole('button', { name: '已保存', exact: true }).click()
  await expect(page.getByText('fixture-only-secret')).toHaveCount(0)
  await expect(page.getByText('fixture-••••')).toBeVisible()
  await page.getByRole('button', { name: '撤销密钥 工作电脑' }).click()
  await page.getByRole('button', { name: '取消', exact: true }).click()
  expect(api.calls.filter((c) => c.method === 'DELETE')).toHaveLength(0)
  await page.getByRole('button', { name: '撤销密钥 工作电脑' }).click()
  await page.getByRole('button', { name: '确认', exact: true }).click()
  await expect(page.getByText('已撤销', { exact: true })).toBeVisible()
})

test('public entry has only two actions and login returns to the requested page', async ({ page, api }, info) => {
  api.member = null
  await page.goto('/pools')
  await expect(page.getByRole('main')).toHaveText(/^登录\s*注册$/)
  await expect(page.getByRole('button')).toHaveCount(2)
  await page.screenshot({ path: info.outputPath('public-entry.png') })
  await page.getByRole('button', { name: '登录' }).click()
  await expect(page.locator('form input')).toHaveCount(2)
  expect(await page.getByLabel('密码').getAttribute('minlength')).toBeNull()
  expect(await page.getByLabel('密码').getAttribute('maxlength')).toBeNull()
  await page.getByLabel('邮箱').fill('admin@example.local')
  await page.getByLabel('密码').fill('fixture-password')
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await expect(page.getByRole('heading', { name:'资源池' })).toBeVisible()
  expect(Object.keys(api.calls.find(c => c.path === '/auth/login')!.body).sort()).toEqual(['email','password'])
})

test('admin creates a one-time invitation and invited member sees only allowed controls', async ({
  page,
  api,
  context,
}) => {
  await page.goto('/members')
  await page.getByRole('button', { name: '生成邀请码' }).click()
  const dialog = page.getByRole('dialog', { name: '一次性邀请码' })
  await expect(dialog).toBeVisible()
  const code = await dialog.locator('code').innerText()
  await context.grantPermissions(['clipboard-read','clipboard-write'])
  await dialog.getByRole('button', { name: '复制邀请码' }).click()
  expect(await page.evaluate(async expected => (await navigator.clipboard.readText()) === expected, code)).toBe(true)
  await dialog.getByRole('button', { name: '完成' }).click()
  await expect(dialog).toHaveCount(0)
  expect(api.calls.find(c=>c.path==='/invitations')?.body).toEqual({})
  await page.getByRole('button', { name: '退出登录' }).click()
  await page.getByRole('button', { name: '注册' }).click()
  await expect(page.locator('form input')).toHaveCount(4)
  await expect(page.locator('form input:required')).toHaveCount(3)
  await page.getByLabel('邮箱').fill('joiner@example.local')
  const newPassword = page.getByLabel('密码', { exact: true })
  await expect(newPassword).toHaveAttribute('minlength', '8')
  await expect(newPassword).toHaveAttribute('maxlength', '256')
  await newPassword.fill('short')
  await page.getByLabel('邀请码', { exact: true }).fill('invalid-fixture')
  await page.getByRole('button', { name: '注册', exact: true }).click()
  expect(api.calls.some(c => c.path === '/auth/register')).toBe(false)
  await newPassword.fill('fixture-password')
  await page.getByRole('button', { name: '注册', exact: true }).click()
  await expect(page.locator('form').getByRole('alert')).toHaveText('邀请码无效或已使用')
  await expect(page.getByLabel('邮箱')).toHaveValue('joiner@example.local')
  await page.getByLabel('邀请码', { exact: true }).fill(code)
  await page.getByRole('button', { name: '注册', exact: true }).click()
  await expect(page.getByRole('heading', { name: '团体总览', exact: true })).toBeVisible()
  await page.getByRole('navigation').getByRole('link', { name:'成员与密钥' }).click()
  await expect(page.getByRole('button', { name:'生成邀请码' })).toHaveCount(0)
  await expect(page.getByRole('cell', { name: 'joiner', exact: true })).toBeVisible()
  await expect(page.getByRole('table')).not.toContainText('@')
  await page.getByRole('navigation').getByRole('link', { name:'资源池' }).click()
  await expect(page.getByRole('button', { name: '添加站点' })).toHaveCount(0)
  await page.getByRole('button', { name: '北岸站', exact: true }).click()
  await expect(page.getByRole('button', { name: '贡献账号', exact: true })).toBeVisible()
  expect(Object.keys(api.calls.find(c => c.path === '/auth/register')!.body).sort()).toEqual(['email','invite_code','password'])
  expect(api.calls.some(c => c.path === '/public/pools')).toBe(false)
  await page.getByRole('navigation').getByRole('link', { name: '请求记录' }).click()
  await expect(page.getByText('req-one', { exact: true })).toBeVisible()
})

test('current boot ACK and live heartbeat are independent and offline instances do not affect resource sync', async ({ page, api }) => {
  const instance = api.config.instances[0]
  Object.assign(instance, { config_version: 5, status: null, version: null, observed_at: null })
  api.config.instances.push(
    { ...instance, instance_id: 'online-applied', version: 5, status: 'applied' },
    { ...instance, instance_id: 'old-rejection', version: 4, status: 'rejected' },
    { ...instance, instance_id: 'current-rejection', version: 5, status: 'rejected' },
    { ...instance, instance_id: 'retired', online: false, version: 5, status: 'rejected' },
    { ...instance, instance_id: 'legacy', online: false, boot_id: null, last_seen_at: null, config_version: null },
  )
  await page.goto('/')
  const noAck = page.getByRole('row', { name: /^gw-one / })
  await expect(noAck).toContainText('在线 · 待应用')
  await expect(noAck).toContainText('v5 / v5')
  await expect(noAck).toContainText('尚无确认')
  await expect(noAck).toContainText('boot-one')
  await expect(page.getByRole('row').filter({ hasText: 'old-rejection' })).toContainText('在线 · 待应用')
  await expect(page.getByRole('row').filter({ hasText: 'current-rejection' })).toContainText('在线 · 应用失败')
  await expect(page.getByRole('row').filter({ hasText: 'retired' })).toContainText('离线')
  const legacy = page.getByRole('row', { name: /^legacy / })
  await expect(legacy).toContainText('离线')
  await expect(legacy).toContainText('— / v5')
  await expect(page.getByText('在线网关已应用')).toContainText('1 / 4')
  for (const row of api.config.instances) row.online = row.instance_id === 'online-applied'
  await page.goto('/pools')
  await expect(page.getByText('已应用', { exact: true })).toBeVisible()
  api.config.instances.forEach(row => { row.online = false })
  await page.reload()
  await expect(page.getByText('无在线网关', { exact: true })).toBeVisible()
  await page.goto('/')
  await expect(page.getByText('无在线网关', { exact: true })).toBeVisible()
  await expect(page.getByText('在线网关已应用')).toHaveCount(0)
})

test('published directory, enabled accounts and all availability states render independently', async ({ page, api }) => {
  const cases: Array<[Model['availability'], string, number]> = [
    ['available', '有可用容量', 3], ['at_capacity', '暂时满载', 2], ['no_accounts', '无启用账号', 0],
    ['unhealthy', '全部资源异常', 1], ['unknown', '无最新观测', 1],
  ]
  const unpublished = api.models[0]
  for (const [availability, label, count] of cases) {
    api.models.push({ ...unpublished, id: availability, name: `模型 ${label}`, published: true, availability, enabled_account_count: count })
  }
  await page.goto('/models')
  for (const [, label, count] of cases) {
    const row = page.getByRole('row').filter({ has: page.getByRole('button', { name: `模型 ${label}`, exact: true }) })
    await expect(row.getByText('已发布', { exact: true })).toBeVisible()
    await expect(row.getByRole('cell', { name: label, exact: true })).toBeVisible()
    await expect(row.getByRole('cell', { name: String(count), exact: true })).toBeVisible()
  }
  const editable = page.getByRole('row').filter({ has: page.getByRole('button', { name: unpublished.name, exact: true }) })
  await expect(editable).toContainText('未发布')
  await editable.getByRole('button', { name: unpublished.name, exact: true }).click()
  await page.getByRole('button', { name: '添加映射' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByRole('combobox', { name: '所属站点' }).selectOption('pool-1')
  await dialog.getByLabel('上游模型名称').fill('mapped-model')
  await dialog.getByRole('button', { name: '保存映射' }).click()
  await expect(editable.getByText('已发布', { exact: true })).toBeVisible()
})

test('pool editor creates, retains, replaces and explicitly deletes write-only headers', async ({ page, api }) => {
  const header = 'X-Test-Token'
  await page.goto('/pools')
  await page.getByRole('button', { name: '添加站点' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('站点名称').fill('新站点')
  await dialog.getByLabel('上游 Base URL').fill('https://example.invalid/v1')
  await dialog.getByRole('button', { name: '添加普通请求头' }).click()
  await dialog.getByLabel('普通请求头名称').fill('X-Locale')
  await dialog.getByLabel('普通请求头值').fill('zh')
  await dialog.getByRole('button', { name: '添加敏感请求头' }).click()
  await dialog.getByLabel('敏感请求头名称').fill('x-locale')
  await expect(dialog.getByLabel('敏感请求头值')).toHaveAttribute('type', 'password')
  await dialog.getByLabel('敏感请求头值').fill('fixture-first-value')
  await dialog.getByRole('button', { name: '保存站点' }).click()
  await expect(dialog.getByRole('alert')).toContainText('请求头名称重复')
  await dialog.getByLabel('敏感请求头名称').fill('User-Agent')
  await dialog.getByRole('button', { name: '保存站点' }).click()
  await expect(dialog.getByRole('alert')).toContainText('由网关管理')
  await dialog.getByLabel('敏感请求头名称').fill(header)
  await dialog.getByRole('button', { name: '保存站点' }).click()
  const edit = page.getByRole('button', { name: '编辑站点 新站点', exact: true })
  await edit.click()
  const replacement = dialog.getByLabel(`替换 ${header} 的值`)
  await expect(replacement).toBeEmpty()
  await expect(dialog.getByText('已配置', { exact: true })).toBeVisible()
  await expect(dialog.getByLabel('普通请求头值')).toHaveValue('zh')
  await expect(page.getByText('fixture-first-value')).toHaveCount(0)
  const write = () => api.calls.filter(c => c.path === '/pools/pool-2' && c.method === 'PATCH').at(-1)?.body
  const created = api.calls.find(c => c.path === '/pools' && c.method === 'POST')!.body
  expect(created.headers).toEqual({ 'X-Locale': 'zh' })
  expect(created.secret_headers).toEqual({ [header]: 'fixture-first-value' })
  await replacement.fill('fixture-discarded')
  await dialog.getByRole('button', { name: '取消', exact: true }).click()
  await edit.click()
  await expect(replacement).toBeEmpty()
  await dialog.getByRole('button', { name: '保存站点' }).click()
  await expect(dialog).toHaveCount(0)
  expect(write()).not.toHaveProperty('secret_headers')
  expect(write()).not.toHaveProperty('remove_secret_headers')
  await edit.click()
  await replacement.fill('fixture-replacement')
  await dialog.getByRole('button', { name: '保存站点' }).click()
  await expect(dialog).toHaveCount(0)
  expect(write()?.secret_headers).toEqual({ [header]: 'fixture-replacement' })
  await edit.click()
  await expect(replacement).toBeEmpty()
  await dialog.getByRole('button', { name: `删除敏感请求头 ${header}`, exact: true }).click()
  await expect(dialog.getByText('待删除', { exact: true })).toBeVisible()
  await dialog.getByRole('button', { name: `撤销删除 ${header}`, exact: true }).click()
  await expect(replacement).toBeEnabled()
  await dialog.getByRole('button', { name: `删除敏感请求头 ${header}`, exact: true }).click()
  await dialog.getByRole('button', { name: '保存站点' }).click()
  await expect(dialog).toHaveCount(0)
  expect(write()?.remove_secret_headers).toEqual([header])
  expect(write()).not.toHaveProperty('secret_headers')
  await edit.click()
  await expect(dialog.getByText(header)).toHaveCount(0)
})

test('registration accepts an optional name and the guest sees only their own login email', async ({ page, api }) => {
  api.member = null
  api.invitation = { id: 'invite', code: 'fixture-invitation', created_at: new Date().toISOString() }
  await page.goto('/register')
  await page.getByLabel('邮箱').fill('other@example.local')
  await page.getByLabel('密码', { exact: true }).fill('fixture-password')
  await page.getByLabel('邀请码', { exact: true }).fill(api.invitation.code)
  await page.getByLabel('显示名称（选填）').fill('夜班成员')
  await page.getByRole('button', { name: '注册', exact: true }).click()
  await page.getByRole('navigation').getByRole('link', { name: '成员与密钥' }).click()
  await expect(page.getByRole('heading', { name: '团队目录' })).toBeVisible()
  await expect(page.getByRole('table')).toContainText('夜班成员')
  await expect(page.getByRole('table')).not.toContainText('@')
  await page.getByRole('button', { name: '我的资料' }).click()
  await expect(page.getByLabel('登录邮箱')).toHaveValue('other@example.local')
  await expect(page.getByLabel('显示名称', { exact: true })).toHaveValue('夜班成员')
  expect(api.calls.find(c => c.path === '/auth/register')?.body.name).toBe('夜班成员')
})

test('profile rename refreshes directory and historical requester and contributor names', async ({ page, api }) => {
  api.requests[0].owner_id = 'me'
  await page.goto('/members')
  await page.getByRole('button', { name: '我的资料' }).click()
  await expect(page.getByLabel('登录邮箱')).toHaveValue('test@example.local')
  await page.getByLabel('显示名称', { exact: true }).fill('新的名字')
  await page.getByRole('button', { name: '保存名称' }).click()
  await expect(page.locator('.profile b')).toHaveText('新的名字')
  await page.getByRole('button', { name: '团队成员' }).click()
  await expect(page.getByRole('table')).toContainText('新的名字')
  await expect(page.getByRole('table')).not.toContainText('@')
  await page.getByRole('navigation').getByRole('link', { name: '请求记录' }).click()
  const row = page.getByRole('row').filter({ hasText: 'req-one' })
  await expect(row).toContainText('新的名字')
  await row.getByRole('button', { name: '查看请求 req-one', exact: true }).click()
  const detail = page.getByRole('dialog')
  for (const label of ['发起成员', '贡献者'])
    await expect(detail.locator('dl > div').filter({ has: page.getByText(label, { exact: true }) }).locator('dd')).toHaveText('新的名字')
  expect(api.calls.find(c => c.path === '/auth/me' && c.method === 'PATCH')?.body).toEqual({ name: '新的名字' })
})

test('retry after read failure and loading indicator', async ({ page, api }) => {
  api.errorPath = '/models'
  await page.goto('/models')
  await expect(page.getByRole('alert')).toContainText('测试中的读取失败')
  api.errorPath = ''
  api.waitPath = '/models'
  await page.getByRole('button', { name: '重试' }).click()
  await expect.poll(() => Boolean(api.resume)).toBe(true)
  api.waitPath = ''
  api.resume?.()
  await expect(page.getByText('团队模型', { exact: true })).toBeVisible()
  api.waitPath = '/models'
  api.resume = null
  await page.getByRole('button', { name: '刷新模型' }).click()
  // A loaded view keeps its known data while polling; a fresh route shows loading.
  await expect.poll(() => Boolean(api.resume)).toBe(true)
  await expect(page.getByText('团队模型', { exact: true })).toBeVisible()
  api.waitPath = ''
  api.resume?.()
  await page.getByRole('navigation').getByRole('link', { name: '接入说明' }).click()
  await expect(page.getByRole('heading', { name: '接入说明' })).toBeVisible()
  api.waitPath = '/models'
  api.resume = null
  await page.getByRole('navigation').getByRole('link', { name: '模型目录' }).click()
  await expect(page.getByRole('status')).toContainText('正在加载')
  api.waitPath = ''
  api.resume?.()
  await expect(page.getByText('团队模型', { exact: true })).toBeVisible()
})
