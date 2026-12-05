// Set the scheme before first paint. The host cookie shares a choice across service ports.
(() => {
  if (customElements.get('platform-theme-switch')) return;
  const root = document.documentElement;
  const script = document.currentScript;
  const legacy = script?.dataset.legacy;
  const adapter = script?.dataset.adapter;
  const system = matchMedia('(prefers-color-scheme: dark)');
  const key = 'platform-theme';
  const valid = value => value === 'dark' || value === 'light';
  let choice;

  function read() {
    try {
      const cookie = document.cookie.split('; ').find(item => item.startsWith(key + '='));
      const value = cookie?.slice(key.length + 1);
      if (valid(value)) return value;
    } catch { /* Storage can be disabled. */ }
    try {
      const value = localStorage.getItem(key) || (legacy && localStorage.getItem(legacy));
      if (valid(value)) return value;
    } catch { /* Use the system preference. */ }
  }

  function apply() {
    const mode = choice || (system.matches ? 'dark' : 'light');
    root.style.colorScheme = mode;
    root.dataset.platformTheme = mode;
    if (adapter === 'class') root.classList.toggle('dark', mode === 'dark');
    window.dispatchEvent(new CustomEvent('platform-theme-change', { detail: mode }));
  }

  function toggle() {
    choice = root.dataset.platformTheme === 'dark' ? 'light' : 'dark';
    try { document.cookie = key + '=' + choice + '; Path=/; Max-Age=31536000; SameSite=Lax'; } catch {}
    try {
      localStorage.setItem(key, choice);
      if (legacy) localStorage.setItem(legacy, choice);
    } catch {}
    apply();
  }

  function sync() {
    choice = read() || choice;
    apply();
  }
  sync();
  system.addEventListener('change', apply);
  window.addEventListener('storage', sync);
  window.addEventListener('pageshow', sync);
  window.addEventListener('focus', sync);
  document.addEventListener('visibilitychange', () => { if (!document.hidden) sync(); });

  class PlatformThemeSwitch extends HTMLElement {
    constructor() {
      super();
      const shadow = this.attachShadow({ mode: 'open' });
      shadow.innerHTML = `
        <style nonce="${script?.nonce || ''}">
          :host { display:inline-flex; flex:0 0 auto; vertical-align:middle; }
          button { box-sizing:border-box; width:54px; height:44px; margin:0; padding:0; border:0;
            display:grid; place-items:center; background:transparent; color:inherit; cursor:pointer; }
          button:focus-visible { outline:2px solid light-dark(#155ca9,#75beff); outline-offset:1px; border-radius:8px; }
          .track { box-sizing:border-box; width:50px; height:28px; display:flex; align-items:center;
            padding:2px; border:1px solid #8797aa; border-radius:100px; background:#dbe4ed; }
          .thumb { width:22px; height:22px; border-radius:50%; display:grid; place-items:center;
            background:#fff; color:#835000; box-shadow:0 1px 3px #16253844; transition:transform .16s ease; }
          [aria-checked=true] .track { background:#3c3c3c; border-color:#858585; }
          [aria-checked=true] .thumb { transform:translateX(22px); background:#e5e2dc; color:#4b4438; }
          [aria-checked=true] .sun, [aria-checked=false] .moon { display:none; }
          @media (prefers-reduced-motion:reduce) { .thumb { transition:none; } }
          @media (forced-colors:active) { .thumb { outline:1px solid ButtonText; } }
        </style>
        <button type="button" role="switch" aria-label="Dark mode"><span class="track"><span class="thumb">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor"
            stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <g class="sun"><circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M2 12h2m16 0h2M4.93 4.93l1.42 1.42m11.3 11.3 1.42 1.42M4.93 19.07l1.42-1.42m11.3-11.3 1.42-1.42"/></g>
            <path class="moon" d="M20.5 14.2A8.8 8.8 0 0 1 9.8 3.5a8.8 8.8 0 1 0 10.7 10.7Z"/>
          </svg></span></span></button>`;
      this.control = shadow.querySelector('button');
      this.control.addEventListener('click', toggle);
      this.update = () => {
        this.control.setAttribute('aria-checked', String(root.dataset.platformTheme === 'dark'));
        this.control.title = root.dataset.platformTheme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode';
      };
    }
    connectedCallback() {
      this.update();
      window.addEventListener('platform-theme-change', this.update);
    }
    disconnectedCallback() { window.removeEventListener('platform-theme-change', this.update); }
  }
  customElements.define('platform-theme-switch', PlatformThemeSwitch);
})();
