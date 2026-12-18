const fs = require('node:fs')
const path = require('node:path')
const { isDeepStrictEqual: same } = require('node:util')
const { createHash } = require('node:crypto')
const sha = (data) => createHash('sha256').update(data).digest('hex')
const exists = fs.existsSync
const read = (f) => fs.readFileSync(f, 'utf8')
const key = (x) => x.serviceName + '/' + x.targetKey
const core = [
  'serviceName',
  'targetKey',
  'version',
  'versionId',
  'previousVersion',
  'previousVersionId',
  'artifactDigest',
  'lastExecutionId',
  'paramSnapshotDigest',
]
const projectRow = (fields, x) => Object.fromEntries(fields.map((k) => [k, x[k] ?? '']))
const compare = (a, b) => (key(a) < key(b) ? -1 : key(a) > key(b) ? 1 : 0)

function running({ pid, start }) {
  if (!/^[1-9]\d*$/.test(pid) || !/^\d+$/.test(start)) return false
  try {
    const stat = read('/proc/' + pid + '/stat')
      .split(') ')
      .at(-1)
      .split(' ')
    return stat[19] === start && !['Z', 'X'].includes(stat[0])
  } catch (e) {
    if (e.code === 'ENOENT' || e.code === 'ESRCH') return false
    throw e
  }
}

function parse(line) {
  const [host, service, version, action, pid, start, rate] = line.split('\t')
  if (
    !/^sample-node-[1-4]$/.test(host) ||
    !['order-api', 'auth-svc', 'cfg-core', 'report-worker'].includes(service) ||
    !/^1\.[01]\.0$/.test(version) ||
    !/^[1-9]\d*$/.test(pid) ||
    !/^\d+$/.test(start) ||
    !/^\d*$/.test(rate)
  )
    throw Error('invalid fixture record')
  const item = { host, service, version, action, pid, start, rate: rate || null }
  return { ...item, running: running(item) }
}

module.exports = ({ cfg, query, check, readInventory, details, write, clean }) => {
  const state = path.join(cfg.stage, 'qa38')
  const attempts = () =>
    exists(state + '/attempts.tsv')
      ? read(state + '/attempts.tsv')
          .split('\n')
          .filter(Boolean)
          .map(parse)
      : []
  function hosts() {
    const agents = Object.entries(cfg.agents).map(([host, pid]) => {
      let up = false
      try {
        up = fs.readlinkSync('/proc/' + pid + '/exe') === cfg.exe
      } catch {}
      return { host, pid, up }
    })
    const root = path.join(state, 'active')
    const files = []
    for (const node of fs.readdirSync(root).sort()) {
      for (const svc of fs.readdirSync(path.join(root, node)).sort()) {
        const dir = path.join(root, node, svc)
        const applied = path.join(dir, 'applied.tsv')
        if (!exists(applied)) throw Error('incomplete service directory')
        const item = parse(read(applied).split('\n')[0])
        const name = svc === 'report-worker' ? 'report-worker.bin' : svc + '.conf'
        const staged = path.join('sample-erp', item.version, svc, name)
        const file = path.join(dir, name)
        const digest = sha(fs.readFileSync(file))
        const expected = cfg.kits[item.version].artifacts[svc + '/' + name]
        const stagedHash = sha(fs.readFileSync(path.join(cfg.stage, staged)))
        const matches =
          digest === expected && digest === stagedHash && node === item.host && svc === item.service
        files.push({
          ...item,
          path: path.relative(cfg.stage, file),
          staged,
          sha256: digest,
          stagedHash,
          expected,
          matches,
        })
      }
    }
    return { agents, files, attempts: attempts() }
  }

  // The stock sample has no uninstall script. Model a field operator removing
  // the verified one-shot installation before acknowledging the UI, not after.
  function removeFourth(frame) {
    const only = frame.hosts.files.filter((x) => x.host === 'sample-node-4')
    if (
      only.length !== 1 ||
      !only[0].matches ||
      only[0].service !== 'order-api' ||
      only[0].version !== '1.1.0' ||
      only[0].rate !== '250' ||
      running(only[0])
    )
      throw Error('refuse to confirm unverified removal')
    const dir = path.join(state, 'active/sample-node-4/order-api')
    fs.renameSync(dir, path.join(state, 'removed-order-api'))
    check(
      !exists(dir) &&
        sha(fs.readFileSync(path.join(state, 'removed-order-api/order-api.conf'))) === only[0].sha256,
      'node 4 removed from active sample and archived before manual confirmation',
    )
  }

  function release() {
    if (!['retry', 'disconnect'].includes(process.env.QA_CASE)) throw Error('unexpected switch')
    fs.unlinkSync(path.join(state, process.env.QA_CASE))
  }

  async function frame(id, tag) {
    const p = id ? await details() : null
    const api = (await readInventory()).map((x) => projectRow(core, x)).sort(compare)
    const { db, seed } = await query(id)
    const machine = hosts()
    const inv = db.inventory.sort(compare)
    check(same(inv, api), tag + ' API vs PG selected inventory fields')
    check(
      inv.every(
        (x) =>
          x.versionId === cfg.ids[x.version] &&
          x.lastExecutionId &&
          (!x.previousVersion || x.previousVersionId === cfg.ids[x.previousVersion]),
      ),
      tag + ' version IDs and execution sources',
    )
    check(
      machine.agents.length === 4 && machine.agents.every((a) => a.up),
      tag + ' four private agent PIDs match binary',
    )
    const records = machine.files
    const target = inv.filter((x) => x.serviceName !== 'db-init')
    const sql = inv.filter((x) => x.serviceName === 'db-init')
    check(sql.length === seed && seed <= 1, tag + ' DB target seed 1.0.0 equals live db-init')
    check(
      records.length === target.length &&
        target.every((x) =>
          records.some(
            (f) =>
              f.matches &&
              f.host === x.targetKey &&
              f.service === x.serviceName &&
              f.version === x.version &&
              !f.running &&
              f.rate === (x.version === '1.1.0' && x.serviceName === 'order-api' ? '250' : null),
          ),
        ),
      tag +
        ' node installation files, kit digests, versions, actual ORDER_RATE_LIMIT and exited scripts match ledger',
    )
    if (!['stop-running', 'disconnect-running', 'disconnect-offline'].includes(tag))
      check(!machine.attempts.some((a) => a.running), tag + ' no outstanding sample script')
    let page = null
    if (p) {
      const plan = (p.planItems || []).map((x) => ({
        ...projectRow(
          [
            'id',
            'serviceName',
            'targetKey',
            'action',
            'fromVersion',
            'toVersion',
            'executionStatus',
            'executionId',
            'executionStepId',
            'checkStatus',
            'attemptCount',
          ],
          x,
        ),
        lastError: clean(x.lastError || ''),
      }))
      page = {
        id: p.id,
        status: p.status,
        name: p.name,
        planDigest: p.planDigest,
        executionRunId: p.executionRunId || null,
        verifyRunId: p.verifyRunId || null,
        precheckRunId: p.precheckRunId || null,
        reportId: p.acceptanceReportId || null,
        actions: p.allowedActions || [],
        readOnly: !!p.readOnly,
        plan,
      }
      check(
        db.project?.id === id &&
          p.id === id &&
          db.project.status === p.status &&
          db.project.executionRunId === (p.executionRunId || '') &&
          db.project.verifyRunId === (p.verifyRunId || '') &&
          db.project.planDigest === p.planDigest,
        tag + ' project, run IDs, status and frozen plan match PG',
      )
      for (const i of db.items) i.lastError = clean(i.lastError)
      check(
        db.items.length === plan.length &&
          plan.every((x) =>
            db.items.some(
              (i) =>
                i.id === x.id &&
                i.status === x.executionStatus &&
                i.count === x.attemptCount &&
                i.lastError === x.lastError &&
                i.run === x.executionId &&
                i.step === x.executionStepId,
            ),
          ),
        tag + ' all plan rows, attempts and backend reasons match PG',
      )
    }
    return { at: new Date().toISOString(), project: page, inventory: api, seed, hosts: machine, db }
  }

  function compareFrames(name, before, after, expected, screens, extra = {}) {
    const diff = []
    for (const k of [...new Set([...before.inventory, ...after.inventory].map(key))].sort()) {
      const b = before.inventory.find((x) => key(x) === k),
        a = after.inventory.find((x) => key(x) === k)
      if (!same(a, b))
        diff.push({
          key: k,
          change: !a ? 'remove' : !b ? 'add' : 'update',
          from: b?.version || null,
          to: a?.version || null,
          previous: a?.previousVersion || null,
        })
    }
    const p = after.project
    const evidence = {
      name,
      expected,
      screens,
      projectId: p.id,
      executionRunId: p.executionRunId,
      verifyRunId: p.verifyRunId,
      diff,
      before,
      after,
      ...extra,
    }
    write(name + '.json', evidence)
    return diff
  }
  function stepChecks(n, b, a, diff) {
    const label = 'step ' + n,
      p = a.project,
      inv = a.inventory
    const changes = p.plan.filter((i) => i.action !== 'skip')
    const op = ['', 'install', 'upgrade', 'scale_out', 'remove', 'rollback'][n]
    const previous = [0, 0, 6, 6, 7, 6, 6, 6][n],
      final = [0, 6, 6, 7, 6, 6, 6, 6][n]
    const changed = [0, 6, 3, 1, 1, 3, 0, 0][n]
    check(
      b.inventory.length === previous && inv.length === final && diff.length === changed,
      label + ' exact before/after counts and delta',
    )
    check(
      inv.filter((x) => x.version === '1.1.0').length === [0, 0, 3, 4, 3, 0, 0, 0][n],
      label + ' exact number at 1.1.0',
    )
    check(
      inv.every(
        (x) =>
          x.serviceName === 'db-init' ||
          { 'cfg-core': [1], 'auth-svc': [2], 'order-api': n === 3 ? [2, 3, 4] : [2, 3], 'report-worker': [3] }[
            x.serviceName
          ]?.some((i) => x.targetKey === 'sample-node-' + i),
      ),
      label + ' expected service placement',
    )
    if (n <= 5) {
      check(
        changes.length === changed &&
          changes.every(
            (i) => i.action === op && i.executionStatus === 'succeeded' && diff.some((d) => d.key === key(i)),
          ),
        label + ' all and only planned items changed',
      )
      if (n !== 4) {
        check(
          !!p.executionRunId &&
            a.db.runs.some((r) => r.id === p.executionRunId && r.status === 'succeeded') &&
            changes.every(
              (i) =>
                i.executionId === p.executionRunId &&
                inv.some(
                  (x) =>
                    key(x) === key(i) && x.lastExecutionId === p.executionRunId && x.version === i.toVersion,
                ),
            ),
          label + ' successful run and changed inventory sources',
        )
      }
      check(p.status === 'pending_acceptance', label + ' waiting for acceptance')
    }
    if (n <= 5) {
      const actions = a.hosts.attempts.slice(b.hosts.attempts.length)
      const need = changes.filter((i) => i.serviceName !== 'db-init' && i.action !== 'remove')
      check(
        actions.length === need.length &&
          need.every((i) =>
            actions.some(
              (x) =>
                x.host === i.targetKey &&
                x.service === i.serviceName &&
                x.action === (op === 'scale_out' ? 'install' : op) &&
                x.version === i.toVersion,
            ),
          ),
        label + ' no duplicate or off-plan script',
      )
      check(
        b.hosts.files
          .filter((f) => !changes.some((i) => f.service === i.serviceName && f.host === i.targetKey))
          .every((f) => a.hosts.files.some((g) => same(f, g))),
        label + ' unaffected installation and PID receipts unchanged',
      )
    }
    if (n === 2 || n === 5)
      check(
        diff.every(
          (d) =>
            /^(auth-svc|order-api)\//.test(d.key) &&
            d.from === d.previous &&
            d.to === (n === 2 ? '1.1.0' : '1.0.0'),
        ) && p.plan.filter((i) => i.action === 'skip').length === 3,
        label + ' auth + two order changes, previous lineage and three unchanged',
      )
    if (n === 2) {
      const batches = a.db.targets
        .filter((t) => t.type === 'script' && t.service === 'order-api')
        .sort((x, y) => x.batch - y.batch)
      check(
        batches.length === 2 &&
          batches.every(
            (t, i) => t.batch === i && t.status === 'succeeded' && t.rate250 && t.start && t.finish,
          ) &&
          batches[0].finish <= batches[1].start,
        'two successful order batches non-overlapping with rate_limit=250',
      )
    }
    if (n === 3 || n === 4)
      check(
        diff[0]?.key === 'order-api/sample-node-4' && diff[0].change === (n === 3 ? 'add' : 'remove'),
        label + ' only node 4 changed',
      )
    if (n === 4)
      check(
        !p.executionRunId &&
          a.db.runs.length === 0 &&
          !a.db.targets.some((x) => x.host === 'sample-node-4') &&
          a.db.removed === 1 &&
          a.db.events.filter((e) => e.type === 'item.removed_confirmed').length === 1,
        'manual confirmation, no dispatch, exactly one audit deletion and event',
      )
    if (n >= 6)
      check(
        p.id === b.project.id &&
          p.executionRunId === b.project.executionRunId &&
          same(b.hosts.files, a.hosts.files) &&
          same(b.inventory, inv),
        label + ' no reinstall or inventory drift',
      )
    if (n === 6)
      check(
        !!p.verifyRunId &&
          a.db.runs.some((r) => r.id === p.verifyRunId && r.status === 'succeeded') &&
          ['verify.started', 'verify.completed'].every(
            (type) => a.db.events.filter((e) => e.type === type).length === 1,
          ),
        'verification run and both PG events',
      )
    if (n === 7)
      check(
        a.db.reports === 1 &&
          p.status === 'accepted' &&
          p.readOnly &&
          p.reportId &&
          p.verifyRunId === b.project.verifyRunId,
        'sealed report matched in PG with plan and artifacts',
      )
  }
  return { frame, compareFrames, attempts, removeFourth, release, stepChecks }
}
