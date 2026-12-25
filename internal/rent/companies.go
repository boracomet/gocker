package rent

// companies are all we know, in the order in which people see them. Nothing here is asked before somebody connects an
// account.
var companies = []*kind{
	hetzner, digitalOcean, vultr, linode, ovh, scalewayKind, upcloudKind, ionos, exoscale, gcoreKind,
	lightsailKind, ec2, googleCloud, azureKind, oracle,

	// These only keep names.
	route53Kind, godaddyKind, porkbunKind, namecomKind, gandiKind, ionosdnsKind, hostingerNamesKind, infomaniakKind,
	inwxKind, netcupKind, bunnyKind, desecKind, ownserverKind,
}
