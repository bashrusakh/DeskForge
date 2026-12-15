/// <reference types="vite/client" />
/// <reference types="element-plus/global" />

// No `declare module '*.vue'` shim: vue-tsc resolves SFCs itself, and a
// wildcard shim would shadow the real component types, turning imported
// components into DefineComponent<{}, {}, unknown> and hiding prop/emit
// mismatches. Plain tsc is no longer used for typechecking this package.

// Core connection.ts reads this opt-in single-node gateway flag; the core
// project declares it in its own vite-env.d.ts, which is outside this
// package's program.
interface Window {
  deskforgeWsProxy?: boolean
}
