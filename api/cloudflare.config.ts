import { bindings, defineConfig, triggers } from 'cf/config';

export default defineConfig({
  worker: {
    name: 'sigmo',
    compatibilityDate: '2026-08-08',
    compatibilityFlags: ['nodejs_compat'],
    entrypoint: 'src/index.ts',
    workersDev: true,
    observability: {
      enabled: true,
      logs: {
        enabled: true,
        invocationLogs: false,
        headSamplingRate: 1,
      },
      // Automatic request spans can retain OAuth callback query parameters.
      traces: {
        enabled: false,
        headSamplingRate: 0.01,
      },
    },
    domains: ['sigmo.952007.xyz'],
    triggers: [
      triggers.scheduled({
        schedule: '0 * * * *',
      }),
      triggers.scheduled({
        schedule: '17 3 * * *',
      }),
    ],
    env: {
      BOT_USERNAME: bindings.text('SigmoProBot'),
      PUSH_TOPIC: bindings.text('com.damon.sigmo'),
      MAINTENANCE_MODE: bindings.text('false'),
      SIGMO_TELEGRAM_BOT_TOKEN: bindings.secret(),
      SIGMO_TELEGRAM_WEBHOOK_SECRET: bindings.secret(),
      SIGMO_LICENSE_PRIVATE_KEY: bindings.secret(),
      SIGMO_LICENSE_PUBLIC_KEY: bindings.secret(),
      SIGMO_CONFIG_ENCRYPTION_KEY: bindings.secret(),
      SIGMO_ADMIN_TELEGRAM_IDS: bindings.secret(),
      SIGMO_APNS_KEY_ID: bindings.secret(),
      SIGMO_APNS_TEAM_ID: bindings.secret(),
      SIGMO_APNS_PRIVATE_KEY: bindings.secret(),
      DB: bindings.d1({
        name: 'sigmo',
        id: '939c5754-8109-47b5-b7e5-3342fd20487f',
      }),
      BUCKET: bindings.r2({
        name: 'sigmo',
      }),
    },
  },
});
