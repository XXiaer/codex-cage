// Older macOS SDKs do not re-export libproc.h through Swift's Darwin module.
// Import the system declaration so updater process identity checks use its C ABI.
#include <libproc.h>
