<script setup lang="ts">
import { Copy, KeyRound } from 'lucide-vue-next'
import { copyValue } from '../data'
const base = `${window.location.origin}/v1`
</script>
<template>
  <div class="page-head"><h1>接入说明</h1></div>
  <section class="section guide">
    <h2>配置 Magpie</h2>
    <ol>
      <li>
        进入「成员与密钥」创建个人 Relay API Key。<RouterLink
          :to="{ path: '/members', query: { tab: 'keys' } }"
          ><KeyRound :size="14" />管理我的密钥</RouterLink
        >
      </li>
      <li>
        在本地 Magpie 添加远程 API Provider，将下面的 Base URL 和刚创建的 Key 填入对应字段。
        <div class="secret">
          <code>{{ base }}</code
          ><button
            class="icon"
            aria-label="复制 Base URL"
            title="复制 Base URL"
            @click="copyValue(base)"
          >
            <Copy />
          </button>
        </div>
      </li>
      <li>
        刷新模型列表，选择所需协议对应的模型。在 Codex 或 Claude Code 中使用该 Magpie
        Provider。<RouterLink to="/models">查看模型与已验证能力</RouterLink>
      </li>
    </ol>
  </section>
  <section class="section">
    <div class="section-head"><h2>模型 API</h2></div>
    <div class="table-wrap">
      <table>
        <thead>
          <tr>
            <th>用途</th>
            <th>方法</th>
            <th>端点</th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="[label, method, path] in [
              ['已发布模型目录', 'GET', '/v1/models'],
              ['OpenAI Responses', 'POST', '/v1/responses'],
              ['OpenAI Chat Completions', 'POST', '/v1/chat/completions'],
              ['Anthropic Messages', 'POST', '/v1/messages'],
              ['Anthropic Token Count', 'POST', '/v1/messages/count_tokens'],
            ]"
            :key="path"
          >
            <td>{{ label }}</td>
            <td class="mono">{{ method }}</td>
            <td class="mono">{{ path }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
