// Notification event codes in words, for the owner. A classic script and a
// module side effect both: Settings → Notifications and the bell's history
// read globalThis.ftwNotifEventName.
(function () {
  // An event's code in words, for the owner. Codes this list lacks still
  // read as words: "storage_failing" becomes "Storage failing".
  var EVENT_NAMES = {
    driver_offline: "A device goes offline",
    "driver.offline": "A device goes offline",
    driver_recovered: "A device is back",
    concurrent_drivers_offline: "Several devices go offline",
    update_available: "A new FTW version",
    "update.available": "A new FTW version",
    fuse_over_limit: "Over the main fuse",
    "fuse.over_limit": "Over the main fuse",
    "control.not_following": "A device does not follow FTW",
    disk_damaged: "A problem with the box's disk",
    backup_overdue: "No new backup",
    battery_calibrating: "A battery starts calibrating",
    "battery.calibrating": "A battery starts calibrating",
    test: "Test notification",
  };
  function eventName(code) {
    if (!code) return "";
    if (Object.prototype.hasOwnProperty.call(EVENT_NAMES, code)) return EVENT_NAMES[code];
    var words = String(code).replace(/[._]+/g, " ").trim();
    return words.charAt(0).toUpperCase() + words.slice(1);
  }
  globalThis.ftwNotifEventName = eventName;
})();
