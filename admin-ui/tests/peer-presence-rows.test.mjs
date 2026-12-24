import test from 'node:test'
import assert from 'node:assert/strict'
import { peerPresenceFromRows } from '../src/utils/peerPresence.ts'

// One device id can match several simpleData peer rows. The server marks only
// the sole matched row, so exactly one non-empty presence is accepted; zero or
// several values (even equal ones) are ambiguous and stay unknown.
const cases = [
  ['no rows', [], undefined],
  ['missing list', undefined, undefined],
  ['null list', null, undefined],
  ['one online row', [{ presence: 'online' }], 'online'],
  ['one offline row', [{ presence: 'offline' }], 'offline'],
  ['one unknown row', [{ presence: 'unknown' }], 'unknown'],
  ['one row with empty presence', [{ presence: '' }], undefined],
  ['one row without the presence field', [{ id: 'device' }], undefined],
  ['one row with a non-string presence', [{ presence: 1 }], undefined],
  ['several rows with one non-empty presence', [{ presence: '' }, {}, { presence: 'offline' }], 'offline'],
  ['several non-empty presences that differ', [{ presence: 'online' }, { presence: 'offline' }], undefined],
  ['several non-empty presences that are equal', [{ presence: 'online' }, { presence: 'online' }], undefined],
]

test('presence is accepted only when exactly one peer row of the device id carries it', () => {
  for (const [name, rows, expected] of cases) {
    assert.equal(peerPresenceFromRows(rows), expected, name)
  }
})
