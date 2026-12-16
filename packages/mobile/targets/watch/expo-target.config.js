const { watchEntitlements } = require("../../plugins/withPersonalIosBuild");

// A function, so the app group follows the phone's bundle id (a personal build
// changes it; see plugins/withPersonalIosBuild.js).
/** @type {import('@bacons/apple-targets/build/config').ConfigFunction} */
module.exports = (config) => ({
  type: "watch",
  name: "AOWatch",
  displayName: "AO",
  bundleIdentifier: ".watch",
  deploymentTarget: "10.0",
  icon: "../../assets/icon.png",
  frameworks: ["SwiftUI", "WatchConnectivity", "WidgetKit"],
  entitlements: watchEntitlements(config),
});
