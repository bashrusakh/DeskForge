import test from 'node:test';
import assert from 'node:assert/strict';
import { classify, changedPaths } from './classify-ci.mjs';

const cases = [
  {
    "paths": [
      "README.md",
      "docs/DEPLOYMENT.md"
    ],
    "want": []
  },
  {
    "paths": [
      "renovate.json"
    ],
    "want": [
      "validate_config"
    ]
  },
  {
    "paths": [
      "api/http/controller/api/login.go"
    ],
    "want": [
      "go",
      "rust",
      "ui",
      "amd64",
      "arm64"
    ]
  },
  {
    "paths": [
      "api/http/router/mfa_test.go"
    ],
    "want": [
      "go"
    ]
  },
  {
    "paths": [
      "api/resources/web/js/package-lock.json",
      "api/resources/web/js/package.json",
      "api/resources/web/js/yarn.lock"
    ],
    "want": [
      "go",
      "ui",
      "amd64"
    ]
  },
  {
    "paths": [
      "admin-ui/src/views/login/login.vue"
    ],
    "want": [
      "ui",
      "amd64"
    ]
  },
  {
    "paths": [
      "admin-ui/package-lock.json"
    ],
    "want": [
      "ui",
      "amd64",
      "arm64"
    ]
  },
  {
    "paths": [
      "server/Cargo.lock",
      "libs/hbb_common/src/tcp.rs"
    ],
    "want": [
      "go",
      "rust",
      "amd64",
      "arm64"
    ]
  },
  {
    "paths": [
      "tests/install_test.sh",
      "compose.standalone.yaml"
    ],
    "want": [
      "installer",
      "amd64",
      "arm64"
    ]
  },
  {
    "paths": [
      "tests/webclient_mfa_browser.sh"
    ],
    "want": [
      "ui",
      "amd64"
    ]
  },
  {
    "paths": [
      "docker/Dockerfile"
    ],
    "want": [
      "go",
      "rust",
      "ui",
      "installer",
      "amd64",
      "arm64"
    ]
  },
  {
    "paths": [
      "new-component/file"
    ],
    "want": [
      "go",
      "rust",
      "ui",
      "installer",
      "amd64",
      "arm64"
    ]
  },
  {
    "paths": [
      ".github/workflows/build.yml"
    ],
    "want": [
      "go",
      "rust",
      "ui",
      "installer",
      "amd64",
      "arm64",
      "validate_config"
    ]
  },
  {
    "paths": [
      "admin-ui/src/App.vue",
      "server/src/main.rs"
    ],
    "want": [
      "go",
      "rust",
      "ui",
      "amd64",
      "arm64"
    ]
  },
  {
    "paths": [
      "api/foo_test.go",
      "README.md"
    ],
    "full": true,
    "want": [
      "go",
      "rust",
      "ui",
      "installer",
      "amd64",
      "arm64"
    ]
  },
  {
    "paths": null,
    "want": [
      "go",
      "rust",
      "ui",
      "installer",
      "amd64",
      "arm64",
      "validate_config"
    ]
  },
  {
    "paths": [],
    "want": [
      "go",
      "rust",
      "ui",
      "installer",
      "amd64",
      "arm64",
      "validate_config"
    ]
  }
];
cases.push(
  { paths: ['api/service/user.go'], want: ['go', 'rust', 'ui', 'amd64', 'arm64'] },
  { paths: ['api/go.sum'], want: ['go', 'rust', 'ui', 'amd64', 'arm64'] },
  { paths: ['api/http/middleware/rustauth.go'], want: ['go', 'rust', 'ui', 'amd64', 'arm64'] }
);
for (const { paths, full, want } of cases) {
  test(JSON.stringify({ paths, full }), () => {
    const flags = classify(paths, full);
    assert.deepEqual(Object.keys(flags).filter(key => flags[key]).sort(), [...want].sort());
  });
}

test('invalid SHA or unavailable history must fail closed', () => {
  assert.equal(changedPaths('invalid', () => { throw new Error('must not run'); }), null);
  assert.equal(changedPaths('a'.repeat(40), () => { throw new Error('missing history'); }), null);
});

test('NUL-separated git paths preserve whitespace and both rename sides', () => {
  const calls = [];
  const paths = changedPaths('a'.repeat(40), (command, args) => {
    calls.push([command, args]);
    return Buffer.from('api/a_test.go\0server/src/file with space.rs\0');
  });
  assert.deepEqual(paths, ['api/a_test.go', 'server/src/file with space.rs']);
  assert.ok(calls[1][1].includes('--no-renames'));
  assert.ok(calls[1][1].includes('-z'));
});
