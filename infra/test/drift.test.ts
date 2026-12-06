import * as fs from 'fs';
import * as path from 'path';
import { build } from './helpers';

// The Go code and the stack name the same things (keys, index, environment variables). If one side
// changes alone the API breaks in AWS and nowhere else, so this reads the Go source and compares.
const root = path.join(__dirname, '..', '..');
const read = (p: string) => fs.readFileSync(path.join(root, p), 'utf8');

describe('Go code and stack agree', () => {
  const t = build();
  const table = Object.values(t.findResources('AWS::DynamoDB::Table'))[0] as any;

  const goConst = (name: string): string => {
    const m = read('internal/store/dynamo/dynamo.go').match(new RegExp(`\\b${name}\\s*=\\s*"([^"]+)"`));
    if (!m) throw new Error(`constant ${name} not found in dynamo.go`);
    return m[1];
  };

  test('partition key, sort key, local index and ttl attribute', () => {
    expect(table.Properties.KeySchema).toEqual([
      { AttributeName: goConst('attrPK'), KeyType: 'HASH' },
      { AttributeName: goConst('attrSK'), KeyType: 'RANGE' },
    ]);
    const lsi = table.Properties.LocalSecondaryIndexes[0];
    expect(lsi.IndexName).toBe(goConst('IndexOrdersByDriver'));
    expect(lsi.KeySchema[1].AttributeName).toBe(goConst('attrLSI'));
    expect(table.Properties.TimeToLiveSpecification.AttributeName).toBe(goConst('attrTTL'));
  });

  test('every environment variable the Lambda requires is set by the stack', () => {
    const main = read('cmd/lambda/main.go');
    const needed = [...main.matchAll(/need\("([A-Z_]+)"\)/g)].map((m) => m[1]);
    expect(needed.length).toBeGreaterThanOrEqual(4);
    const fn = Object.values(t.findResources('AWS::Lambda::Function')).find(
      (f: any) => f.Properties.Handler === 'bootstrap',
    ) as any;
    for (const name of needed) {
      expect(Object.keys(fn.Properties.Environment.Variables)).toContain(name);
    }
  });

  test('the Go code uses no DynamoDB call the role does not allow', () => {
    const src = read('internal/store/dynamo/dynamo.go');
    const used: Record<string, string> = {
      'st.db.GetItem': 'dynamodb:GetItem',
      'st.db.PutItem': 'dynamodb:PutItem',
      'st.db.Query': 'dynamodb:Query',
      'st.db.BatchWriteItem': 'dynamodb:BatchWriteItem',
      'st.db.TransactWriteItems': 'dynamodb:TransactWriteItems',
      'types.Update{': 'dynamodb:UpdateItem',
      'types.Put{': 'dynamodb:PutItem',
    };
    const policies = Object.values(t.findResources('AWS::IAM::Policy')) as any[];
    const allowed: string[] = policies
      .flatMap((p) => p.Properties.PolicyDocument.Statement)
      .flatMap((s: any) => (Array.isArray(s.Action) ? s.Action : [s.Action]));
    for (const [needle, action] of Object.entries(used)) {
      if (src.includes(needle)) expect(allowed).toContain(action);
    }
    expect(src).not.toMatch(/st\.db\.(Scan|DeleteItem|TransactGetItems)/);
  });
});
