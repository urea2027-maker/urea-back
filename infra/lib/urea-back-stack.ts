import * as path from 'path';
import * as cdk from 'aws-cdk-lib';
import * as apigwv2 from 'aws-cdk-lib/aws-apigatewayv2';
import { HttpLambdaIntegration } from 'aws-cdk-lib/aws-apigatewayv2-integrations';
import * as budgets from 'aws-cdk-lib/aws-budgets';
import * as cloudwatch from 'aws-cdk-lib/aws-cloudwatch';
import * as cwActions from 'aws-cdk-lib/aws-cloudwatch-actions';
import * as cognito from 'aws-cdk-lib/aws-cognito';
import * as dynamodb from 'aws-cdk-lib/aws-dynamodb';
import * as iam from 'aws-cdk-lib/aws-iam';
import * as lambda from 'aws-cdk-lib/aws-lambda';
import * as logs from 'aws-cdk-lib/aws-logs';
import * as s3 from 'aws-cdk-lib/aws-s3';
import * as sns from 'aws-cdk-lib/aws-sns';
import * as subs from 'aws-cdk-lib/aws-sns-subscriptions';
import { Construct } from 'constructs';
import { createUreaBackData, ORDERS_BY_DRIVER_INDEX } from './urea-back-data';

export interface UreaBackStackProps extends cdk.StackProps {
  /** Exact origins that may call the API from a browser or a native shell. Never `*`. */
  frontOrigins: string[];
  /** Receives the alarms and the budget warnings. */
  alertEmail: string;
  /** Monthly cost (USD) that triggers the budget warnings. */
  monthlyBudgetUsd: number;
  /** Folder with the Lambda binary (`bootstrap`), built by `make lambda`. */
  lambdaDir?: string;
  /**
   * Caps concurrent executions (a cost and abuse shield). Defaults to 5; set lower if the account's
   * concurrency quota is unusually small, or higher when traffic grows.
   */
  reservedConcurrency?: number;
  /** Requests per second (and burst) for the whole API; extra requests get 429. */
  apiRateLimit?: number;
  apiBurstLimit?: number;
  /** Stricter limit for the login route. */
  loginRateLimit?: number;
  loginBurstLimit?: number;
}

export class UreaBackStack extends cdk.Stack {
  public readonly table: dynamodb.Table;
  public readonly photos: s3.Bucket;
  public readonly userPool: cognito.UserPool;
  public readonly api: apigwv2.HttpApi;
  public readonly fn: lambda.Function;

  constructor(scope: Construct, id: string, props: UreaBackStackProps) {
    super(scope, id, props);

    if (props.frontOrigins.length === 0 || new Set(props.frontOrigins).size !== props.frontOrigins.length) {
      throw new Error('frontOrigins must contain one or more unique exact origins');
    }
    for (const origin of props.frontOrigins) {
      let valid = origin === 'capacitor://localhost';
      try {
        const parsed = new URL(origin);
        valid ||= !parsed.hostname.includes('*') && parsed.origin === origin && (parsed.protocol === 'https:' ||
          (parsed.hostname === 'localhost' && parsed.protocol === 'http:'));
      } catch {
        valid = false;
      }
      if (!valid) {
        throw new Error(`frontOrigins: "${origin}" is not an allowed origin; provide an exact HTTPS origin, localhost, or capacitor://localhost`);
      }
    }
    if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(props.alertEmail)) {
      throw new Error('alertEmail must be an email address');
    }
    if (!Number.isFinite(props.monthlyBudgetUsd) || props.monthlyBudgetUsd <= 0) {
      throw new Error('monthlyBudgetUsd must be a positive number');
    }
    const concurrency = props.reservedConcurrency;
    if (concurrency !== undefined && (!Number.isInteger(concurrency) || concurrency < 1 || concurrency > 1000)) {
      throw new Error('reservedConcurrency must be an integer between 1 and 1000');
    }
    for (const [name, value] of Object.entries({
      apiRateLimit: props.apiRateLimit,
      apiBurstLimit: props.apiBurstLimit,
      loginRateLimit: props.loginRateLimit,
      loginBurstLimit: props.loginBurstLimit,
    })) {
      if (value !== undefined && (!Number.isFinite(value) || value <= 0)) {
        throw new Error(`${name} must be a positive number`);
      }
    }
    cdk.Tags.of(this).add('app', 'urea');

    const data = createUreaBackData(this, { frontOrigins: props.frontOrigins });
    this.table = data.table;
    this.photos = data.photos;
    this.userPool = data.userPool;

    // ---- Users ------------------------------------------------------------------------------
    const client = this.userPool.addClient('Web', {
      userPoolClientName: 'urea-web',
      generateSecret: false, // a browser or phone app cannot keep a secret
      authFlows: { userPassword: true },
      preventUserExistenceErrors: true,
      enableTokenRevocation: true,
      // The API has no refresh endpoint yet, so a token must last a working day.
      idTokenValidity: cdk.Duration.hours(8),
      accessTokenValidity: cdk.Duration.hours(8),
      refreshTokenValidity: cdk.Duration.days(1),
      readAttributes: new cognito.ClientAttributes()
        .withStandardAttributes({ email: true, emailVerified: true, fullname: true, profilePicture: true })
        .withCustomAttributes('role', 'companyId'),
      // Email and display name are writable; profile photo, role and company are administrator-managed.
      writeAttributes: new cognito.ClientAttributes().withStandardAttributes({ email: true, fullname: true }),
    });

    // ---- API --------------------------------------------------------------------------------
    const logGroup = new logs.LogGroup(this, 'ApiLogs', {
      retention: logs.RetentionDays.ONE_MONTH,
      removalPolicy: cdk.RemovalPolicy.DESTROY,
    });
    this.fn = new lambda.Function(this, 'Api', {
      description: 'urea-back API',
      runtime: lambda.Runtime.PROVIDED_AL2023,
      architecture: lambda.Architecture.ARM_64,
      handler: 'bootstrap',
      code: lambda.Code.fromAsset(props.lambdaDir ?? path.join(__dirname, '..', '..', 'bin', 'lambda')),
      memorySize: 256,
      timeout: cdk.Duration.seconds(25), // API Gateway gives up at 30 s
      reservedConcurrentExecutions: concurrency,
      logGroup,
      environment: {
        TABLE_NAME: this.table.tableName,
        PHOTOS_BUCKET: this.photos.bucketName,
        COGNITO_USER_POOL_ID: this.userPool.userPoolId,
        COGNITO_CLIENT_ID: client.userPoolClientId,
        LOG_LEVEL: 'info',
      },
    });

    // Least privilege: exactly the calls the code makes, on exactly these resources.
    this.fn.addToRolePolicy(
      new iam.PolicyStatement({
        sid: 'DataTable',
        actions: ['dynamodb:GetItem', 'dynamodb:PutItem', 'dynamodb:UpdateItem', 'dynamodb:Query', 'dynamodb:BatchWriteItem', 'dynamodb:TransactWriteItems'],
        resources: [this.table.tableArn, `${this.table.tableArn}/index/${ORDERS_BY_DRIVER_INDEX}`],
      }),
    );
    this.fn.addToRolePolicy(
      new iam.PolicyStatement({
        sid: 'PhotosPresign', // the signed URLs carry these permissions
        actions: ['s3:PutObject', 's3:GetObject'],
        resources: [this.photos.arnForObjects('*')],
      }),
    );
    this.fn.addToRolePolicy(
      new iam.PolicyStatement({
        sid: 'ManageCompanyUsers',
        actions: [
          'cognito-idp:ListUsers',
          'cognito-idp:AdminCreateUser',
          'cognito-idp:AdminUpdateUserAttributes',
          'cognito-idp:AdminDisableUser',
          'cognito-idp:AdminEnableUser',
          'cognito-idp:AdminDeleteUser',
        ],
        resources: [this.userPool.userPoolArn],
      }),
    );

    this.api = new apigwv2.HttpApi(this, 'Http', {
      apiName: 'urea-back',
      description: 'urea-back HTTP API',
      defaultIntegration: new HttpLambdaIntegration('LambdaIntegration', this.fn),
      corsPreflight: {
        allowOrigins: props.frontOrigins,
        allowMethods: [apigwv2.CorsHttpMethod.GET, apigwv2.CorsHttpMethod.POST, apigwv2.CorsHttpMethod.PUT, apigwv2.CorsHttpMethod.DELETE, apigwv2.CorsHttpMethod.OPTIONS],
        allowHeaders: ['Authorization', 'Content-Type'],
        maxAge: cdk.Duration.minutes(10),
      },
    });
    const loginRoutes = this.api.addRoutes({
      path: '/auth/login',
      methods: [apigwv2.HttpMethod.POST],
      integration: new HttpLambdaIntegration('LoginIntegration', this.fn),
    });
    const loginRoute = loginRoutes[0];
    if (!loginRoute) {
      throw new Error('The explicit POST /auth/login route was not created');
    }
    const stage = this.api.defaultStage?.node.defaultChild as apigwv2.CfnStage;
    stage.node.addDependency(loginRoute);
    stage.defaultRouteSettings = {
      throttlingRateLimit: props.apiRateLimit ?? 20,
      throttlingBurstLimit: props.apiBurstLimit ?? 40,
    };
    stage.routeSettings = {
      'POST /auth/login': {
        ThrottlingRateLimit: props.loginRateLimit ?? 2, // routeSettings is passed through as is: PascalCase
        ThrottlingBurstLimit: props.loginBurstLimit ?? 5,
      },
    };

    // ---- Alarms and budget ------------------------------------------------------------------
    const alerts = new sns.Topic(this, 'Alerts', { displayName: 'urea-back alerts' });
    alerts.addSubscription(new subs.EmailSubscription(props.alertEmail));
    const alarm = (name: string, metric: cloudwatch.IMetric, threshold: number, description: string) =>
      new cloudwatch.Alarm(this, name, {
        metric,
        threshold,
        evaluationPeriods: 1,
        comparisonOperator: cloudwatch.ComparisonOperator.GREATER_THAN_OR_EQUAL_TO_THRESHOLD,
        treatMissingData: cloudwatch.TreatMissingData.NOT_BREACHING,
        alarmDescription: description,
      }).addAlarmAction(new cwActions.SnsAction(alerts));
    const five = cdk.Duration.minutes(5);
    alarm('LambdaErrors', this.fn.metricErrors({ period: five, statistic: 'Sum' }), 1, 'The API function raised errors');
    alarm('LambdaThrottles', this.fn.metricThrottles({ period: five, statistic: 'Sum' }), 1, 'The API function was throttled');
    alarm(
      'Api5xx',
      this.api.metricServerError({ period: five, statistic: 'Sum' }),
      3,
      'The API answered several 5xx in 5 minutes',
    );
    alarm(
      'TableThrottled',
      this.table.metricThrottledRequestsForOperations({
        operations: [dynamodb.Operation.GET_ITEM, dynamodb.Operation.PUT_ITEM, dynamodb.Operation.QUERY, dynamodb.Operation.TRANSACT_WRITE_ITEMS],
        period: five,
      }),
      1,
      'DynamoDB throttled requests: the on-demand ceiling was reached',
    );

    new budgets.CfnBudget(this, 'Budget', {
      budget: {
        budgetName: 'urea-back-monthly',
        budgetType: 'COST',
        timeUnit: 'MONTHLY',
        budgetLimit: { amount: props.monthlyBudgetUsd, unit: 'USD' },
      },
      notificationsWithSubscribers: [
        { threshold: 50, type: 'ACTUAL' },
        { threshold: 80, type: 'ACTUAL' },
        { threshold: 100, type: 'FORECASTED' },
      ].map((n) => ({
        notification: {
          notificationType: n.type,
          comparisonOperator: 'GREATER_THAN',
          threshold: n.threshold,
          thresholdType: 'PERCENTAGE',
        },
        subscribers: [{ subscriptionType: 'EMAIL', address: props.alertEmail }],
      })),
    });

    // ---- What the front-end and the team need ------------------------------------------------
    new cdk.CfnOutput(this, 'ApiUrl', { value: this.api.apiEndpoint, description: 'Set VITE_API_URL to this' });
    new cdk.CfnOutput(this, 'UserPoolId', { value: this.userPool.userPoolId });
    new cdk.CfnOutput(this, 'UserPoolClientId', { value: client.userPoolClientId });
    new cdk.CfnOutput(this, 'TableName', { value: this.table.tableName });
    new cdk.CfnOutput(this, 'PhotosBucket', { value: this.photos.bucketName });
  }
}
