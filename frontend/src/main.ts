import './style.css'
import { mount } from 'svelte'
import App from './App.svelte'

// Standalone Vite preview has no Wails runtime. Give the generated bridge a
// harmless stand-in so the shell still renders; Wails supplies the real one.
declare global {
  interface Window { runtime?: Record<string, unknown>; go?: unknown }
}
if (!window.runtime) {
  const unlisten = () => () => {}
  window.runtime = new Proxy({}, {
    get: (_target, key) => (key === 'EventsOn' || key === 'EventsOnMultiple' ? unlisten : () => Promise.resolve(undefined)),
  })
}
if (!window.go) {
  const callable = () => Promise.resolve([])
  const service = new Proxy(callable, { get: () => service })
  window.go = new Proxy({}, { get: () => service })
}

const app = mount(App, {
  target: document.getElementById('app')!
})

export default app
