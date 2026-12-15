// Validates app.json with homey-lib, the validator the homey CLI runs. The
// CLI itself needs Node 24 and Docker; this needs neither.
//   node scripts/validate.js [debug|publish]
const path = require('node:path');
const { App } = require('homey-lib');

new App(path.resolve(__dirname, '..'))
  .validate({ level: process.argv[2] ?? 'debug' })
  .then(() => console.log('app.json is valid'))
  .catch((e) => {
    console.error(e.message);
    process.exitCode = 1;
  });
