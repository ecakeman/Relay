import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
export default defineConfig({ plugins: [vue()], build: {rollupOptions: {output: {manualChunks: {widgets: ['element-plus'], vue: ['vue']}}}} })
