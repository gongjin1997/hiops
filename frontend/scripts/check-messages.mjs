#!/usr/bin/env node
/**
 * 没人用的文案和常量：模块顶层的对象（文案、常量表、JSON）里，没有任何页面读到的成员。npm run lint 时跑。
 * eslint 和 knip 只看得到“整个对象有没有人用”，看不到对象里的某一条，所以单独查。
 * 做法：用 TypeScript 找出每个标识符指向哪个成员；整个对象被传出去（比如当参数、当 props）时，里面的都算用到。
 */
import path from 'node:path'
import ts from 'typescript'

const root = path.resolve(path.dirname(new URL(import.meta.url).pathname), '..')
const isTest = (file) => /\/(test|testing|testkit)\/|\.test\./.test(file)
const config = ts.getParsedCommandLineOfConfigFile(
  path.join(root, 'tsconfig.app.json'),
  {},
  {
    ...ts.sys,
    onUnRecoverableConfigFileDiagnostic: (d) => {
      throw new Error(ts.flattenDiagnosticMessageText(d.messageText, '\n'))
    },
  },
)
const program = ts.createProgram(
  config.fileNames.filter((file) => !isTest(file)),
  { ...config.options, noEmit: true },
)
const checker = program.getTypeChecker()
const files = program
  .getSourceFiles()
  .filter(
    (f) => f.fileName.startsWith(path.join(root, 'src')) && !f.fileName.endsWith('schema.d.ts'),
  )

/** 有人读过的成员声明；整个被用掉的对象 */
const read = new Set()
const taken = new Set()

const unwrap = (node) => {
  while (
    node &&
    (ts.isAsExpression(node) ||
      ts.isParenthesizedExpression(node) ||
      ts.isSatisfiesExpression(node))
  )
    node = node.expression
  return node
}
const declarations = (symbol) => {
  if (symbol && symbol.flags & ts.SymbolFlags.Alias) symbol = checker.getAliasedSymbol(symbol)
  return symbol?.declarations ?? []
}
const atModuleLevel = (node) => {
  while (node && !ts.isSourceFile(node)) {
    if (ts.isFunctionLike(node)) return false
    node = node.parent
  }
  return true
}

/** 一条声明背后的对象字面量，中间隔着别名也能找到 */
function objectOf(declaration) {
  if (ts.isShorthandPropertyAssignment(declaration)) {
    const target = declarations(checker.getShorthandAssignmentValueSymbol(declaration))[0]
    return target ? objectOf(target) : null
  }
  let node = null
  if (ts.isSourceFile(declaration)) node = declaration.statements[0]?.expression
  else if (ts.isPropertyAssignment(declaration) || ts.isVariableDeclaration(declaration))
    node = unwrap(declaration.initializer)
  for (let hops = 0; hops < 5 && node; hops++) {
    if (!ts.isIdentifier(node) && !ts.isPropertyAccessExpression(node)) break
    const name = ts.isIdentifier(node) ? node : node.name
    const target = declarations(checker.getSymbolAtLocation(name))[0]
    node =
      target && (ts.isPropertyAssignment(target) || ts.isVariableDeclaration(target))
        ? unwrap(target.initializer)
        : null
  }
  return node && ts.isObjectLiteralExpression(node) ? node : null
}

/** 一个表达式取到的对象字面量，和 a.b 里 b 指的那个成员 */
function literalOf(expression) {
  const node = unwrap(expression)
  if (!node) return null
  if (ts.isObjectLiteralExpression(node)) return node
  if (ts.isPropertyAccessExpression(node)) {
    const member = memberOf(node)
    if (member) return objectOf(member)
  }
  if (!ts.isPropertyAccessExpression(node) && !ts.isIdentifier(node)) return null
  const name = ts.isIdentifier(node) ? node : node.name
  for (const declaration of declarations(checker.getSymbolAtLocation(name))) {
    const found =
      (ts.isIdentifier(node) &&
        ts.isVariableDeclaration(declaration) &&
        declaration.initializer &&
        literalOf(declaration.initializer)) ||
      objectOf(declaration)
    if (found) return found
  }
  return null
}
const memberOf = (access) =>
  literalOf(access.expression)?.properties.find((p) => p.name?.text === access.name.text)

/** 方括号里能是哪几个键；类型只写到 string 时说不清，返回空，整个对象算用到 */
function keysOf(access) {
  const type = checker.getTypeAtLocation(access.argumentExpression)
  const parts = type.isUnion() ? type.types : [type]
  return parts.every((t) => t.isStringLiteral()) ? parts.map((t) => t.value) : null
}

const mark = (declaration, whole) => {
  read.add(declaration)
  const object = whole && objectOf(declaration)
  if (object) taken.add(object)
}

function visitIdentifier(node) {
  const { parent } = node
  if (
    (ts.isPropertyAssignment(parent) && parent.name === node) ||
    (ts.isVariableDeclaration(parent) && parent.name === node) ||
    ts.isImportSpecifier(parent) ||
    ts.isImportClause(parent) ||
    ts.isExportSpecifier(parent)
  )
    return
  if (ts.isBindingElement(parent) && (parent.propertyName ?? parent.name) === node) {
    const property = checker.getTypeAtLocation(parent.parent).getProperty(node.text)
    for (const declaration of declarations(property)) mark(declaration, true)
  }
  const access = ts.isPropertyAccessExpression(parent) && parent.name === node ? parent : node
  const outer = access.parent
  // 这几种只是经过这个对象，不算把它整个用掉
  const passing =
    (ts.isPropertyAccessExpression(outer) && outer.expression === access) ||
    (ts.isElementAccessExpression(outer) && outer.expression === access && !!keysOf(outer)) ||
    (ts.isVariableDeclaration(outer) && outer.initializer === access) ||
    (ts.isAsExpression(outer) && ts.isVariableDeclaration(outer.parent)) ||
    (ts.isShorthandPropertyAssignment(parent) && parent.name === node && atModuleLevel(parent)) ||
    (ts.isPropertyAssignment(outer) && outer.initializer === access && atModuleLevel(outer)) ||
    ts.isTypeQueryNode(outer) ||
    ts.isQualifiedName(outer)
  const member = access !== node && memberOf(access)
  if (member) mark(member, !passing)
  const symbol = ts.isShorthandPropertyAssignment(parent)
    ? checker.getShorthandAssignmentValueSymbol(parent)
    : checker.getSymbolAtLocation(node)
  for (const declaration of declarations(symbol)) mark(declaration, !passing)
}

function visit(node) {
  if (ts.isIdentifier(node)) visitIdentifier(node)
  if (ts.isElementAccessExpression(node)) {
    const type = checker.getTypeAtLocation(node.expression)
    const passing = ts.isPropertyAccessExpression(node.parent) && node.parent.expression === node
    const literal = literalOf(node.expression)
    for (const key of keysOf(node) ?? []) {
      const own = literal?.properties.filter((p) => (p.name?.text ?? p.name?.getText()) === key)
      for (const declaration of [...(own ?? []), ...declarations(type.getProperty(key))]) {
        mark(declaration, !passing)
        // a[k].b：每个可能的 a[k] 里的 b 都算用到
        const inner = passing && objectOf(declaration)
        const next = inner && inner.properties.find((p) => p.name?.text === node.parent.name.text)
        if (next) mark(next, true)
      }
    }
  }
  ts.forEachChild(node, visit)
}
for (const file of files) visit(file)

const problems = []
/** 写了具体类型的对象由类型管；Record 和 as const 不算 */
const typed = (type) =>
  !!type &&
  !(
    ts.isTypeReferenceNode(type) && ['Record', 'const', 'Partial'].includes(type.typeName.getText())
  )

function report(object, file, names) {
  if (taken.has(object)) return
  let up = object.parent
  while (
    ts.isAsExpression(up) ||
    ts.isSatisfiesExpression(up) ||
    ts.isParenthesizedExpression(up)
  ) {
    if (typed(up.type)) return
    up = up.parent
  }
  if (ts.isVariableDeclaration(up) && typed(up.type)) return
  for (const property of object.properties) {
    if (ts.isSpreadAssignment(property)) continue
    const name = [...names, property.name.text ?? property.name.getText(file)]
    if (!read.has(property)) {
      const { line } = file.getLineAndCharacterOfPosition(property.getStart(file))
      problems.push(`${path.relative(root, file.fileName)}:${line + 1} ${name.join('.')}`)
    } else if (ts.isPropertyAssignment(property)) {
      const child = unwrap(property.initializer)
      if (ts.isObjectLiteralExpression(child)) report(child, file, name)
    }
  }
}
for (const file of files)
  for (const statement of file.statements) {
    if (ts.isExpressionStatement(statement) && file.fileName.endsWith('.json')) {
      if (ts.isObjectLiteralExpression(statement.expression)) report(statement.expression, file, [])
    } else if (ts.isVariableStatement(statement)) {
      for (const declaration of statement.declarationList.declarations) {
        const object = unwrap(declaration.initializer)
        if (object && ts.isObjectLiteralExpression(object))
          report(object, file, [declaration.name.getText(file)])
      }
    }
  }

if (problems.length) {
  console.error(problems.join('\n'))
  console.error(`没有页面用到的文案和常量 ${problems.length} 条，删掉它们`)
  process.exit(1)
}
console.log(`没人用的文案和常量检查通过（${files.length} 个文件）`)
