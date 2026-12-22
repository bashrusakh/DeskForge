// Plain `tsc` (the typecheck:js program) cannot read Vue single-file
// components; vue-tsc resolves them for the main typecheck. This shim keeps the
// JS-check program focused on scripts, not SFC template typing.
declare module '*.vue' {
  import type { DefineComponent } from 'vue'
  const component: DefineComponent<Record<string, unknown>, Record<string, unknown>, unknown>
  export default component
}
