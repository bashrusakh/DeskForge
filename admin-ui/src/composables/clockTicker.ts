export interface Clock {
  now: () => number
  schedule: (fn: () => void, delay: number) => ReturnType<typeof setInterval>
  cancel: (id: ReturnType<typeof setInterval>) => void
}

export interface ClockTicker {
  start: () => void
  stop: () => void
}

export function createClockTicker (publish: (now: number) => void, interval = 1000, clock: Clock = {
  now: Date.now,
  schedule: (fn, delay) => globalThis.setInterval(fn, delay),
  cancel: id => globalThis.clearInterval(id),
}): ClockTicker {
  let timer: ReturnType<typeof setInterval> | null = null
  const tick = () => publish(clock.now())
  return {
    start () {
      tick()
      if (timer === null) timer = clock.schedule(tick, interval)
    },
    stop () {
      if (timer !== null) clock.cancel(timer)
      timer = null
    },
  }
}
