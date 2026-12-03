import { expect } from '@playwright/test'
import { test } from './fixture'

test('dashboard reports mixed ACKs and mobile routes stay within viewport', async ({ page, api }, info) => {
  api.config.instances.push({ instance_id: 'gw-two', version: 5, status: 'rejected', observed_at: new Date().toISOString(), error: '测试配置错误' })
  await page.goto('/')
  await expect(page.getByRole('heading', { name: '团体总览' })).toBeVisible()
  await expect(page.getByText('应用失败', { exact: true })).toBeVisible()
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
  await expect(page.locator('form input')).toHaveCount(3)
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
  await page.getByRole('navigation').getByRole('link', { name:'资源池' }).click()
  await expect(page.getByRole('button', { name: '添加站点' })).toHaveCount(0)
  await page.getByRole('button', { name: '北岸站', exact: true }).click()
  await expect(page.getByRole('button', { name: '贡献账号', exact: true })).toBeVisible()
  expect(Object.keys(api.calls.find(c => c.path === '/auth/register')!.body).sort()).toEqual(['email','invite_code','password'])
  expect(api.calls.some(c => c.path === '/public/pools')).toBe(false)
  await page.getByRole('navigation').getByRole('link', { name: '请求记录' }).click()
  await expect(page.getByText('req-one', { exact: true })).toBeVisible()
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
  await page.getByRole('button', { name: '刷新模型' }).click()
  // A loaded view keeps its known data while polling; a fresh route shows loading.
  api.waitPath = ''
  api.resume?.()
  await page.getByRole('navigation').getByRole('link', { name: '接入说明' }).click()
  api.waitPath = '/models'
  api.resume = null
  await page.getByRole('navigation').getByRole('link', { name: '模型目录' }).click()
  await expect(page.getByRole('status')).toContainText('正在加载')
  api.waitPath = ''
  api.resume?.()
  await expect(page.getByText('团队模型', { exact: true })).toBeVisible()
})
