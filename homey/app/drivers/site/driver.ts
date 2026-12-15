import { Driver } from 'homey';

// One FTW core runs per app, so there is one site device to add.
class SiteDriver extends Driver {
  async onPairListDevices() {
    return [{ name: 'FTW site', data: { id: 'ftw-site' } }];
  }
}

module.exports = SiteDriver;
