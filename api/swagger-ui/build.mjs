import { copyFileSync, mkdirSync, rmSync } from 'node:fs';

const source = new URL('./node_modules/swagger-ui-dist/', import.meta.url);
const output = new URL('../resources/swagger/', import.meta.url);
const assets = [
  'index.html', 'index.css', 'swagger-ui.css',
  'swagger-ui-bundle.js', 'swagger-ui-standalone-preset.js',
  'oauth2-redirect.html', 'oauth2-redirect.js',
  'favicon-16x16.png', 'favicon-32x32.png',
  'LICENSE', 'NOTICE',
  'swagger-ui-bundle.js.LICENSE.txt', 'swagger-ui-standalone-preset.js.LICENSE.txt',
];

rmSync(output, { recursive: true, force: true });
mkdirSync(output, { recursive: true });
for (const name of assets) {
  copyFileSync(new URL(name, source), new URL(name, output));
}
copyFileSync(new URL('./swagger-initializer.js', import.meta.url),
  new URL('swagger-initializer.js', output));
