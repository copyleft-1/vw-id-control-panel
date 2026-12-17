// VW HUB 面板 service worker
// 目的：从手机主屏幕启动时秒开、内网断一下也能看到界面
// 注意：/api/* 一律走网络，避免开关状态读到旧值

const CACHE = 'vwhub-v2';
const ASSETS = ['/', '/car.png', '/icon-192.png', '/manifest.webmanifest'];

self.addEventListener('install', e => {
  e.waitUntil(caches.open(CACHE).then(c => c.addAll(ASSETS)).then(() => self.skipWaiting()));
});

self.addEventListener('activate', e => {
  e.waitUntil(
    caches.keys().then(keys => Promise.all(keys.filter(k => k !== CACHE).map(k => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', e => {
  const url = new URL(e.request.url);
  if (e.request.method !== 'GET') return;
  if (url.pathname.startsWith('/api/')) return;   // 状态类接口不缓存

  if (e.request.mode === 'navigate') {
    // 页面：先网络，失败回退缓存
    e.respondWith(
      fetch(e.request).then(r => {
        const copy = r.clone();
        caches.open(CACHE).then(c => c.put('/', copy));
        return r;
      }).catch(() => caches.match('/'))
    );
    return;
  }

  // 图片资源：先网络，失败回退缓存（保证换图能立刻生效）
  if (/\\.(jpg|jpeg|png|webp)$/i.test(url.pathname)) {
    e.respondWith(
      fetch(e.request).then(r => {
        const copy = r.clone();
        caches.open(CACHE).then(c => c.put(e.request, copy));
        return r;
      }).catch(() => caches.match(e.request))
    );
    return;
  }

  // 静态资源：缓存优先
  e.respondWith(
    caches.match(e.request).then(hit => hit || fetch(e.request).then(r => {
      const copy = r.clone();
      caches.open(CACHE).then(c => c.put(e.request, copy));
      return r;
    }))
  );
});
