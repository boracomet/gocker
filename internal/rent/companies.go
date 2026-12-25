package rent

// companies are all we know, in the order in which people see them. Nothing here is asked before somebody connects an
// account.
var companies = []*kind{
	digitalOcean, linode, ovh, exoscale, ionos, upcloudKind, googleCloud, scalewayKind, oracle,
}
