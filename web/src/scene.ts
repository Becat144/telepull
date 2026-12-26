// 离线程序化风景插画生成器（移植自 docs/TelePull-preview.html）
// scene(0) 为工作台快速下载横幅插画，scene(1..8) 为 16:9 山景/城市/极光矢量封面。
// dark=true 时生成适配暗色主题的横幅配色，所有结果缓存在内存 Map 中避免重复计算。

const artwork = new Map<string, string>()

export function scene(id: number, dark = false): string {
  // 规范 id 范围到 0..8，负任务 id 也能安全映射
  const keyId = ((Math.trunc(id || 0) % 9) + 9) % 9
  const cacheKey = `${keyId}:${dark ? 'dark' : 'light'}`
  const cached = artwork.get(cacheKey)
  if (cached) return cached

  const hero = keyId === 0
  const w = hero ? 1160 : 480
  const h = hero ? 212 : 270
  let seed = 93 + keyId * 137 + (dark ? 7 : 0)
  const rnd = () => ((seed = (seed * 16807) % 2147483647) / 2147483647)

  const palettes = [
    'b2dfff effaff ffffe6 b3e0fa 81c8fb 51a3f7 337eee 145bc8',
    '174882 b1e9ff ffe9ba 80accc 567d99 245671 103d52 092939',
    '68468a ff9268 ffe793 c1777a 8c4661 512d58 302044 17162d',
    '023b69 0d92ac 79eee1 42a6b5 20869c 066078 063959 031d38',
    '6795bf fde0a4 fff9dc bba491 937778 536866 2e5253 152f36',
    '070e32 374895 fc8c99 5a57a0 333670 172859 101a3c 060f26',
    '622f42 ff9f5a ffeeb9 e8894e c75437 963537 542133 30162d',
    '144e75 7ad6e8 f9faf4 85b9c0 387886 1c5a68 153d43 0e2628',
    '160f35 563689 63e8cb 385583 1a335f 162650 0c1740 050f29',
  ]
  const p = palettes[keyId].split(' ').map(c => '#' + c)

  let s = `<svg xmlns="http://www.w3.org/2000/svg" preserveAspectRatio="${hero ? 'xMidYMid slice' : 'none'}" viewBox="0 0 ${w} ${h}" width="${w}" height="${h}">`
  const path = (d: string, c: string, a = 1) => (s += `<path d="${d}" fill="${c}" opacity="${a}"/>`)
  function grad(n: string, c: [string, number?][], dir = 'x2="0" y2="1"') {
    s += `<linearGradient id="${n}" ${dir}>${c.map((v, i) => `<stop offset="${i / (c.length - 1)}" stop-color="${v[0]}" stop-opacity="${v[1] ?? 1}"/>`).join('')}</linearGradient>`
  }
  const dot = (x: number, y: number, r: number, c: string, a = 1) => (s += `<circle cx="${x}" cy="${y}" r="${r}" fill="${c}" opacity="${a}"/>`)
  const box = (x: number, y: number, b: number, t: number, c: string, a = 1) => path(`M${x} ${y}h${b}v${t}h-${b}Z`, c, a)

  grad('sky', [[p[0]], [p[1]], [p[2]], [p[1]]])
  box(0, 0, w, h, 'url(#sky)')

  function ridge(coords: number[], c: string, chaos = 0.5) {
    const points: string[] = []
    function seg(x: number, y: number, X: number, Y: number) {
      if (X - x <= 3) {
        points.push(Math.round(x) + ' ' + Math.round(y))
        return
      }
      const m = (x + X) / 2
      const n = (y + Y) / 2 + (rnd() - 0.5) * Math.pow(X - x, 0.77) * chaos
      seg(x, y, m, n)
      seg(m, n, X, Y)
    }
    for (let i = 2; i < coords.length; i += 2) seg(...(coords.slice(i - 2, i + 2) as [number, number, number, number]))
    path('M' + points.join('L') + 'L' + coords.slice(-2).join(' ') + 'V' + h + 'H0Z', c)
  }

  function birds(x: number, y: number, n: number, color: string) {
    for (let i = 0; i < n; i++) {
      s += `<path transform="translate(${x + rnd() * 85} ${y + rnd() * 37}) scale(${rnd() * 0.8 + 0.45})" d="M-8 -2 Q-4 -3 0 0 Q4 -5 9 -5 Q4 -4 0 2 Q-3 -1 -8 -2" fill="${color}"/>`
    }
  }

  function pine(x: number, y: number, b: number, c: string) {
    let d = 'M0 0'
    for (let j = 1; j <= 7; j++) d += `L${j * 2.45 + 3} ${j * 13 + 6}l-${j * 1.8 + 1} -2`
    s += `<g transform="translate(${x} ${y - b}) scale(${b / 100})" fill="${c}"><path d="${d}L0 100Z"/><path transform="scale(-1 1)" d="${d}L0 100Z"/></g>`
  }

  if (hero) {
    // 远山与飞行轨迹集中在右侧，左侧为标题及链接输入框留白。
    const sky = dark ? ['#162743', '#1b3961', '#28568c'] : ['#e8f3ff', '#dcf0ff', '#b7ddff']
    const hills = dark ? ['#39699a', '#2f5b8f', '#244c7d', '#173b6a'] : ['#b7d9fb', '#99c8f6', '#78b1ee', '#4f94dc']
    grad('air', sky.map(color => [color]), '')
    box(0, 0, w, h, 'url(#air)')
    grad('mist', [[sky[0], 0], [sky[0], .15], [sky[0], .8]])
    box(0, 0, w, h, 'url(#mist)')
    ridge([0,212,410,210,555,182,638,195,769,162,839,170,941,137,1000,152,1126,93,1160,108], hills[0], .22)
    ridge([0,214,556,212,713,182,778,194,865,167,950,183,1077,136,1134,153,1160,144], hills[1], .26)
    ridge([0,215,737,213,895,175,969,190,1046,163,1103,169,1160,143], hills[2], .28)
    ridge([0,215,944,212,1080,176,1160,157], hills[3], .22)
    grad('veil', [[sky[0]], [sky[0], .95], [sky[0], .8], [sky[0], .38], [sky[0], .05]], '')
    box(0, 0, w, h, 'url(#veil)')
    s += `<path d="M680 166C726 173 733 106 799 120S886 132 938 79" fill="none" stroke="${dark ? '#90c5ff' : '#3086f7'}" stroke-width="2" stroke-dasharray="6 7" stroke-linecap="round"/>`
    grad('paper', [['#ffffff'], ['#e1edff']])
    grad('fold', [['#639bdc'], ['#c6def7']])
    s += '<g transform="translate(899 34) rotate(-6 54 34)" style="filter:drop-shadow(1px 6px 5px #275ba540)">'
    path('M0 22L109 0 40 42Z', 'url(#paper)')
    path('M40 42L109 0 43 70Z', 'url(#fold)')
    path('M43 70L54 48 109 0Z', '#5486c8')
    path('M51 47L109 0 80 65Z', 'url(#paper)')
    s += '</g>'
  } else {
    const sun = keyId === 2 ? 335 : keyId === 6 ? 240 : 137
    if ([4, 2, 6, 7].includes(keyId)) {
      for (let i = 7; i > 0; i--) dot(sun, 103, 31 + i * 9, p[2], 0.045)
      dot(sun, 103, keyId === 6 ? 56 : 28, p[2])
    }
    if ([5, 8].includes(keyId)) {
      for (let i = 0; i < 130; i++) dot(rnd() * w, rnd() * 146, rnd() * 1.45, 'white', rnd())
      dot(340, 56, 16, '#ffebcb')
    }
    if (keyId === 8) {
      grad('n', [['#34ffef', 0], ['#34ffef', 0.23], ['#53ffd3', 0.86]])
      for (let x = 0; x < 480; x += 2) box(x, 0, 2, 82 + 31 * Math.cos(x / 56) + 6 * Math.sin(x / 19) + rnd() * 4, 'url(#n)', 0.5 + rnd() * 0.48)
    }
    if (keyId === 3) {
      for (let i = 0; i < 22; i++) {
        const x = rnd() * 500
        path(`M${x} 0l-142 270h22L${x + 36} 0Z`, '#abefff', rnd() * 0.09)
      }
      for (let i = 0; i < 80; i++) dot(rnd() * 480, rnd() * 270, rnd() * 2, 'white', rnd() * 0.4)
      path('M45 87 Q94 77 107 113 C138 110 173 94 224 97 Q251 83 262 91 L255 98 Q357 92 381 121 Q390 141 363 146 Q292 161 252 139 Q205 182 173 167 Q205 158 216 133 Q153 117 102 120 Q83 147 49 142 L84 115Z', p[6])
      path('M375 138Q348 162 261 139Q335 144 375 138', '#73bbc6', 0.53)
      for (let i = 0; i < 20; i++) {
        const x = 320 + rnd() * 95, y = 175 + rnd() * 32
        path(`M${x} ${y}l7 -2 4 2 -4 2 -7 -3Z`, p[6])
      }
      ridge([0, 140, 83, 218, 226, 268, 320, 260, 480, 191], p[6], 1.6)
      ridge([0, 173, 114, 263, 291, 290, 480, 222], p[7], 1.4)
    } else {
      for (let i = 0; i < 19; i++) box(rnd() * 480, rnd() * 140, rnd() * 147, 1 + rnd() * 3, 'white', rnd() * 0.14)
      ridge([0, 97, 83, 121, 168, 90, 263, 127, 367, 97, 480, 111], p[3], 0.83)
      ridge([0, 98, 58, 121, 135, 153, 232, 117, 273, 141, 381, 102, 480, 73], p[4], 0.72)
      if (keyId === 1 || keyId === 8) {
        ridge([0, 161, 97, 107, 135, 136, 242, 32, 331, 111, 358, 86, 480, 167], p[4], 1)
        path('M80 127L97 107 135 136 242 32 331 111 358 86 417 129 359 95 346 118 331 111 322 122 305 95 290 99 256 67 274 107 238 78 202 130 216 91 153 147Z', keyId === 8 ? '#849fbe' : '#ffffff')
        path('M242 32L216 91 185 116 210 85 135 136Z', '#9fc8de')
      }
      ridge([0, 115, 80, 132, 221, 190, 383, 136, 480, 118], p[5], 0.68)
      if (keyId === 5 || keyId === 2) {
        for (let i = 0; i < 48; i++) {
          const x = i * 11, y = 125 + rnd() * 37
          box(x, y, 13, 70, p[5])
          for (let j = 0; j < 10; j++) box(x + rnd() * 10, y + rnd() * 49, 1.6, 1.5, '#ffcf94')
        }
        if (keyId === 5) {
          for (let i = 0; i < 22; i++) {
            const x = i * 23, y = 66 + rnd() * 84
            box(x, y, 25, 138, p[6])
            for (let j = 0; j < 23; j++) box(x + 2 + Math.floor(rnd() * 4) * 5, y + rnd() * 79, 2, 4, rnd() > 0.5 ? '#fba58b' : '#7c97fc', rnd())
          }
          box(190, 29, 3, 90, '#20134c')
          box(183, 54, 16, 64, p[6])
          dot(191, 29, 2, '#f78780')
        }
        if (keyId === 2) {
          path('M95 180L106 60 118 180M76 116Q100 106 106 99Q110 105 137 116L116 120 116 134 96 134 96 120Z', p[6])
          for (let j = 0; j < 3; j++) path(`M${72 - j * 5} ${132 + j * 17}q32 -9 35 -18q4 10 40 18l-23 4v15h-34v-15Z`, p[6])
          box(105, 48, 2, 70, p[6])
          birds(187, 34, 6, p[6])
        }
      }
      if (keyId !== 6) {
        grad('lake', [[p[3]], [p[5]]])
        box(0, 185, 480, 85, 'url(#lake)')
        for (let i = 0; i < 136; i++) box(rnd() * 480, 185 + rnd() * 85, 3 + rnd() * 60, rnd() * 2, p[2], rnd() * 0.35)
        for (let i = 0; i < 33; i++) box(sun - 45 + rnd() * 60, 185 + rnd() * 85, rnd() * 30, 2, p[2], 0.4)
      } else {
        path('M0 122Q100 128 184 168T480 148V270H0Z', p[4])
        path('M0 211Q91 156 229 195T480 135V270H0Z', p[5])
        path('M0 201Q92 139 212 194L0 246Z', '#ffab56')
        birds(94, 20, 3, p[6])
      }
      ridge([0, 167, 108, 216, 244, 270, 355, 225, 480, 167], p[6], 0.75)
      if ([1, 4, 7, 8].includes(keyId)) {
        for (let j = 0; j < 100; j++) {
          const x = rnd() * 480
          pine(x, 178 + Math.min(x, 480 - x) * 0.43, 8 + rnd() * 41, p[6])
        }
        for (const x of [5, 58, 403, 458, 474]) pine(x, 260, 90 + rnd() * 111, p[7])
      }
      if (keyId === 4) {
        birds(202, 72, 7, p[6])
        dot(166, 194, 2, p[2])
      }
      if (keyId === 7) {
        birds(209, 54, 4, p[6])
        path('M197 207h58l-14 6h-32Z', p[7])
        path('M230 204v-60l-28 60ZM234 204v-46l18 46Z', '#fff6de')
      }
      ridge([0, 211, 115, 264, 244, 282, 368, 248, 480, 212], p[7], 0.7)
    }
  }
  s += `<filter id="grain"><feTurbulence type="fractalNoise" baseFrequency=".68" numOctaves="3" stitchTiles="stitch"/></filter><rect width="100%" height="100%" filter="url(#grain)" opacity="${hero ? 0.047 : 0.13}"/></svg>`
  const url = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(s)
  artwork.set(cacheKey, url)
  return url
}
