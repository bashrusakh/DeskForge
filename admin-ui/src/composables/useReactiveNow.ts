import { onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, type Ref } from 'vue'
import { createClockTicker } from './clockTicker.ts'

// A local expiry clock, not a server-presence probe. It does not reload rows,
// reset selection or change pagination while the operator is working.
export function useReactiveNow (interval = 1000): Ref<number> {
  const now = ref(Date.now())
  const ticker = createClockTicker(value => { now.value = value }, interval)
  let active = false
  const visibility = () => {
    if (active && !document.hidden) ticker.start()
    else ticker.stop()
  }
  const activate = () => {
    if (!active) {
      active = true
      document.addEventListener('visibilitychange', visibility)
    }
    visibility()
  }
  const deactivate = () => {
    active = false
    document.removeEventListener('visibilitychange', visibility)
    ticker.stop()
  }
  onMounted(activate)
  onActivated(activate)
  onDeactivated(deactivate)
  onBeforeUnmount(deactivate)
  return now
}
