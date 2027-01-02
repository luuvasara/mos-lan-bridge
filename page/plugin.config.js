// MOS reads this file as the plugin's manifest, and reads it as text: name, displayName,
// version and the other fields are matched as `key: 'literal'`, so nothing here is computed.
export default {
  name: 'lan-bridge',
  displayName: 'LAN Bridge',
  description: 'Containers, server and VMs reach each other on your LAN.',
  version: '2027.102.1',
  // Empty: the Plugins page then draws the package's icon.png, the picture the hub shows.
  icon: '',
  author: 'luuvasara',
  homepage: 'https://github.com/luuvasara/mos-lan-bridge',
};
