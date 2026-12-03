import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: './tests',
  testMatch: '**/*.spec.ts',
  fullyParallel: true,
  workers: 2,
  timeout: 40000,
  use: {
    baseURL: 'http://127.0.0.1:4309',
    locale: 'zh-CN',
    viewport: { width: 1380, height: 850 },
    launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || undefined },
  },
  webServer: {
    command: 'npm run dev -- --port 4309 --strictPort',
    url: 'http://127.0.0.1:4309',
    reuseExistingServer: false,
    timeout: 60000,
  },
})
