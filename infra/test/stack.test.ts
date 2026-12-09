import { Match, Template } from 'aws-cdk-lib/assertions';
import { build } from './helpers';

describe('data', () => {
  const t = build();

  test('the table has the keys, the local index and the ttl the Go code expects', () => {
    t.hasResourceProperties('AWS::DynamoDB::Table', {
      KeySchema: [
        { AttributeName: 'pk', KeyType: 'HASH' },
        { AttributeName: 'sk', KeyType: 'RANGE' },
      ],
      LocalSecondaryIndexes: [
        {
          IndexName: 'lsi1',
          KeySchema: [
            { AttributeName: 'pk', KeyType: 'HASH' },
            { AttributeName: 'lsi1sk', KeyType: 'RANGE' },
          ],
          Projection: { ProjectionType: 'ALL' },
        },
      ],
      TimeToLiveSpecification: { AttributeName: 'ttl', Enabled: true },
    });
  });

  test('the table is on demand, with a spending ceiling, backups and protection against deletion', () => {
    t.hasResourceProperties('AWS::DynamoDB::Table', {
      BillingMode: 'PAY_PER_REQUEST',
      OnDemandThroughput: { MaxReadRequestUnits: 200, MaxWriteRequestUnits: 100 },
      PointInTimeRecoverySpecification: { PointInTimeRecoveryEnabled: true },
      DeletionProtectionEnabled: true,
    });
    t.hasResource('AWS::DynamoDB::Table', { DeletionPolicy: 'Retain', UpdateReplacePolicy: 'Retain' });
  });

  test('the photo bucket is private, encrypted, TLS only and kept on stack deletion', () => {
    t.hasResourceProperties('AWS::S3::Bucket', {
      PublicAccessBlockConfiguration: {
        BlockPublicAcls: true,
        BlockPublicPolicy: true,
        IgnorePublicAcls: true,
        RestrictPublicBuckets: true,
      },
      BucketEncryption: { ServerSideEncryptionConfiguration: [Match.objectLike({ ServerSideEncryptionByDefault: { SSEAlgorithm: 'AES256' } })] },
      OwnershipControls: { Rules: [{ ObjectOwnership: 'BucketOwnerEnforced' }] },
    });
    t.hasResource('AWS::S3::Bucket', { DeletionPolicy: 'Retain' });
    t.hasResourceProperties('AWS::S3::BucketPolicy', {
      PolicyDocument: {
        Statement: Match.arrayWith([
          Match.objectLike({ Effect: 'Deny', Condition: { Bool: { 'aws:SecureTransport': 'false' } } }),
        ]),
      },
    });
  });

  test('the bucket only accepts browser uploads and reads from the listed origins', () => {
    const buckets = Object.values(t.findResources('AWS::S3::Bucket'));
    const rules = (buckets[0] as any).Properties.CorsConfiguration.CorsRules;
    for (const rule of rules) {
      expect(rule.AllowedOrigins).toEqual(['https://app.urea.example']);
    }
    expect(rules.flatMap((r: any) => r.AllowedMethods).sort()).toEqual(['GET', 'PUT']);
  });
});

describe('users', () => {
  const t = build();

  test('nobody can sign up on their own; passwords are long and complex', () => {
    t.hasResourceProperties('AWS::Cognito::UserPool', {
      AdminCreateUserConfig: { AllowAdminCreateUserOnly: true },
      Policies: {
        PasswordPolicy: Match.objectLike({
          MinimumLength: 12,
          RequireLowercase: true,
          RequireUppercase: true,
          RequireNumbers: true,
          RequireSymbols: true,
        }),
      },
      DeletionProtection: 'ACTIVE',
    });
  });

  test('role and company are custom attributes of the pool', () => {
    t.hasResourceProperties('AWS::Cognito::UserPool', {
      Schema: Match.arrayWith([
        Match.objectLike({ Name: 'role', AttributeDataType: 'String' }),
        Match.objectLike({ Name: 'companyId', AttributeDataType: 'String' }),
      ]),
    });
  });

  test('the app client can update only email and display name', () => {
    const clients = Object.values(t.findResources('AWS::Cognito::UserPoolClient')) as any[];
    expect(clients).toHaveLength(1);
    const p = clients[0].Properties;
    expect(p.GenerateSecret).toBe(false);
    expect([...p.ExplicitAuthFlows].sort()).toEqual(['ALLOW_REFRESH_TOKEN_AUTH', 'ALLOW_USER_PASSWORD_AUTH']);
    expect(p.PreventUserExistenceErrors).toBe('ENABLED');
    expect(p.EnableTokenRevocation).toBe(true);
    expect(p.WriteAttributes).toBeDefined();
    for (const attr of p.WriteAttributes) {
      expect(attr).not.toMatch(/picture|role|companyId/);
    }
    expect([...p.WriteAttributes].sort()).toEqual(['email', 'name']);
    expect(p.ReadAttributes).toContain('picture');
    expect(p.ReadAttributes).toEqual(expect.arrayContaining(['custom:role', 'custom:companyId']));
  });

  test('the pool declares the profile picture attribute used by the app client', () => {
    t.hasResourceProperties('AWS::Cognito::UserPool', {
      Schema: Match.arrayWith([Match.objectLike({ Name: 'picture', Mutable: true })]),
    });
  });
});

describe('api', () => {
  const t = build();

  test('the function runs the Go binary on arm64 with the environment the code asks for', () => {
    t.hasResourceProperties('AWS::Lambda::Function', {
      Runtime: 'provided.al2023',
      Architectures: ['arm64'],
      Handler: 'bootstrap',
      Timeout: 25,
      Environment: {
        Variables: Match.objectLike({
          TABLE_NAME: Match.anyValue(),
          PHOTOS_BUCKET: Match.anyValue(),
          COGNITO_USER_POOL_ID: Match.anyValue(),
          COGNITO_CLIENT_ID: Match.anyValue(),
        }),
      },
    });
  });

  test('the function role is least privilege: only scoped data, photo and user-pool actions', () => {
    const policies = Object.values(t.findResources('AWS::IAM::Policy')) as any[];
    const statements = policies.flatMap((p) => p.Properties.PolicyDocument.Statement);
    const actions: string[] = statements.flatMap((s: any) => (Array.isArray(s.Action) ? s.Action : [s.Action]));
    expect(actions.length).toBeGreaterThan(0);
    for (const a of actions) {
      expect(a).not.toMatch(/\*/);
    }
    expect(actions.sort()).toEqual(
      [
        'cognito-idp:AdminCreateUser', 'cognito-idp:AdminDeleteUser', 'cognito-idp:AdminDisableUser',
        'cognito-idp:AdminEnableUser', 'cognito-idp:AdminUpdateUserAttributes', 'cognito-idp:ListUsers',
        'dynamodb:BatchWriteItem', 'dynamodb:GetItem', 'dynamodb:PutItem', 'dynamodb:Query',
        'dynamodb:TransactWriteItems', 'dynamodb:UpdateItem', 's3:GetObject', 's3:PutObject',
      ].sort(),
    );
    for (const s of statements) {
      expect(JSON.stringify(s.Resource)).not.toBe('"*"');
    }
  });

  test('the function is not reachable except through the API', () => {
    t.resourceCountIs('AWS::Lambda::Url', 0);
  });

  test('CORS lists the exact origins, never *', () => {
    t.hasResourceProperties('AWS::ApiGatewayV2::Api', {
      CorsConfiguration: Match.objectLike({
        AllowOrigins: ['https://app.urea.example'],
        AllowHeaders: ['Authorization', 'Content-Type'],
      }),
    });

    const api = Object.values(t.findResources('AWS::ApiGatewayV2::Api'))[0] as any;
    expect(JSON.stringify(api.Properties.CorsConfiguration)).not.toContain('"*"');
  });

  test('CORS allows the user deletion endpoint', () => {
    const api = Object.values(t.findResources('AWS::ApiGatewayV2::Api'))[0] as any;
    expect(api.Properties.CorsConfiguration.AllowMethods).toContain('DELETE');
  });

  test('the whole API is throttled, and the login more strictly', () => {
    t.hasResourceProperties('AWS::ApiGatewayV2::Stage', {
      DefaultRouteSettings: { ThrottlingRateLimit: 20, ThrottlingBurstLimit: 40 },
      RouteSettings: { 'POST /auth/login': { ThrottlingRateLimit: 2, ThrottlingBurstLimit: 5 } },
    });
    t.hasResourceProperties('AWS::ApiGatewayV2::Route', { RouteKey: 'POST /auth/login' });
  });

  test('the default stage waits for the login route before applying route settings', () => {
    const resources = t.toJSON().Resources;
    const loginRoute = Object.entries(resources).find(
      ([, resource]: [string, any]) => resource.Type === 'AWS::ApiGatewayV2::Route' && resource.Properties.RouteKey === 'POST /auth/login',
    );
    const stage = Object.values(resources).find((resource: any) => resource.Type === 'AWS::ApiGatewayV2::Stage') as any;
    if (!loginRoute || !stage) throw new Error('Expected the API login route and default stage');
    expect(stage.DependsOn).toContain(loginRoute[0]);
  });

  test('logs are kept for a month, not forever', () => {
    t.hasResourceProperties('AWS::Logs::LogGroup', { RetentionInDays: 30 });
  });
});

describe('alerts and cost', () => {
  const t = build();

  test('errors, throttling, 5xx and DynamoDB throttling raise an alarm that emails the team', () => {
    t.resourceCountIs('AWS::CloudWatch::Alarm', 4);
    t.hasResourceProperties('AWS::SNS::Subscription', { Protocol: 'email', Endpoint: 'ops@urea.example' });
    const alarms = Object.values(t.findResources('AWS::CloudWatch::Alarm')) as any[];
    for (const a of alarms) expect(a.Properties.AlarmActions).toHaveLength(1);
  });

  test('a monthly budget warns at 50% and 80% of the spend and when 100% is forecast', () => {
    t.hasResourceProperties('AWS::Budgets::Budget', {
      Budget: Match.objectLike({ BudgetType: 'COST', TimeUnit: 'MONTHLY', BudgetLimit: { Amount: 5, Unit: 'USD' } }),
      NotificationsWithSubscribers: Match.arrayWith([
        Match.objectLike({ Notification: Match.objectLike({ Threshold: 50, NotificationType: 'ACTUAL' }) }),
        Match.objectLike({ Notification: Match.objectLike({ Threshold: 80, NotificationType: 'ACTUAL' }) }),
        Match.objectLike({ Notification: Match.objectLike({ Threshold: 100, NotificationType: 'FORECASTED' }) }),
      ]),
    });
  });

  test('uses account concurrency by default and supports an explicit function reservation', () => {
    const lambdas = (tt: Template) => Object.values(tt.findResources('AWS::Lambda::Function')) as any[];
    expect(lambdas(t)[0].Properties.ReservedConcurrentExecutions).toBeUndefined();
    const reserved = build({ reservedConcurrency: 8 });
    reserved.hasResourceProperties('AWS::Lambda::Function', { ReservedConcurrentExecutions: 8 });
  });
});

describe('input checks', () => {
  test.each(['*', 'http://evil.example.com', 'ftp://x', 'https://*.example.com', 'https://a b', 'https://example.com/path', ''])(
    'refuses the origin %p',
    (origin) => {
      expect(() => build({ frontOrigins: [origin] })).toThrow(/not an allowed origin/);
    },
  );

  test.each(['https://app.urea.example', 'https://localhost', 'capacitor://localhost', 'http://localhost:5173'])('accepts the origin %p', (origin) => {
    expect(() => build({ frontOrigins: [origin] })).not.toThrow();
  });

  test('refuses an alert email that is not an email', () => {
    expect(() => build({ alertEmail: 'nobody' })).toThrow(/alertEmail/);
  });

  test('requires a positive budget and a safe concurrency limit', () => {
    expect(() => build({ monthlyBudgetUsd: 0 })).toThrow(/monthlyBudgetUsd/);
    expect(() => build({ reservedConcurrency: 0 })).toThrow(/reservedConcurrency/);
    expect(() => build({ reservedConcurrency: 1.5 })).toThrow(/reservedConcurrency/);
  });

  test('requires at least one exact origin and rejects duplicates', () => {
    expect(() => build({ frontOrigins: [] })).toThrow(/frontOrigins/);
    expect(() => build({ frontOrigins: ['https://app.urea.example', 'https://app.urea.example'] })).toThrow(/frontOrigins/);
  });
});
