import { createRouter, createWebHistory } from 'vue-router'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/login', name: 'login', meta: { authPage: true }, component: () => import('./components/Auth.vue') },
    { path: '/register', name: 'register', meta: { authPage: true }, component: () => import('./components/Auth.vue') },
    { path: '/', name: 'dashboard', component: () => import('./views/Dashboard.vue') },
    { path: '/pools', name: 'pools', component: () => import('./views/Pools.vue') },
    { path: '/models', name: 'models', component: () => import('./views/Models.vue') },
    { path: '/members', name: 'members', component: () => import('./views/Members.vue') },
    { path: '/usage', name: 'usage', component: () => import('./views/Usage.vue') },
    { path: '/guide', name: 'guide', component: () => import('./views/Guide.vue') },
    { path: '/:pathMatch(.*)*', redirect: '/' },
  ],
})
