// Minimal ambient types for nprogress, which ships no declarations.
declare module 'nprogress' {
  interface NProgressOptions {
    minimum?: number
    template?: string
    easing?: string
    speed?: number
    trickle?: boolean
    trickleSpeed?: number
    showSpinner?: boolean
    parent?: string
    barSelector?: string
    spinnerSelector?: string
  }

  interface NProgress {
    configure (options: NProgressOptions): NProgress
    start (): NProgress
    done (force?: boolean): NProgress
    set (value: number): NProgress
    inc (amount?: number): NProgress
    isStarted (): boolean
    status: number | null
  }

  const nprogress: NProgress
  export default nprogress
}
