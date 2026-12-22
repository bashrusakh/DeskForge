export function createClockTicker(publish, interval = 1000, clock = {
  now: Date.now,
  schedule: (callback, delay) => globalThis.setInterval(callback, delay),
  cancel: id => globalThis.clearInterval(id),
}) {
  let timer = null
  const tick = () => publish(clock.now())
  return {
    start() {
      tick()
      if (timer === null) timer = clock.schedule(tick, interval)
    },
    stop() {
      if (timer !== null) clock.cancel(timer)
      timer = null
    },
  }
}
