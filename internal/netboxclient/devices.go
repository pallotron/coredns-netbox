package netboxclient

import (
	"context"
	"fmt"
	"net/url"
	"sync"
)

// DeviceRecord is the slice of a NetBox device (or virtual machine) that
// device-record generation needs: the name and the ids of its primary and
// out-of-band IPs. Status is informational — nothing filters on it, so a
// racked-but-reachable device still resolves (spec §1).
type DeviceRecord struct {
	Name         string
	Status       string
	PrimaryIP4ID int // 0 = unset
	OOBIPID      int // 0 = unset; devices only, VMs have no oob_ip
}

type deviceListResponse struct {
	Count   int          `json:"count"`
	Results []deviceItem `json:"results"`
}

type deviceItem struct {
	Name      string     `json:"name"`
	Status    *valueInfo `json:"status"`
	PrimaryIP *idInfo    `json:"primary_ip4"`
	OOBIP     *idInfo    `json:"oob_ip"`
}

type valueInfo struct {
	Value string `json:"value"`
}

type idInfo struct {
	ID int `json:"id"`
}

func (d deviceItem) toRecord() DeviceRecord {
	rec := DeviceRecord{Name: d.Name}
	if d.Status != nil {
		rec.Status = d.Status.Value
	}
	if d.PrimaryIP != nil {
		rec.PrimaryIP4ID = d.PrimaryIP.ID
	}
	if d.OOBIP != nil {
		rec.OOBIPID = d.OOBIP.ID
	}
	return rec
}

// FetchDevices retrieves all devices and virtual machines from NetBox with
// the same retry/backoff semantics as FetchIPAddresses. No status filter is
// applied — device status must never gate DNS (the IP publish-status policy
// on the ip-addresses fetch is the only record gate).
func (c *Client) FetchDevices(ctx context.Context) ([]DeviceRecord, error) {
	return withRetry(ctx, c, "Netbox device fetch", c.fetchDevicesOnce)
}

// fetchDevicesOnce fetches devices and virtual machines concurrently (within
// the client-wide request limit) and returns devices first, then VMs.
func (c *Client) fetchDevicesOnce(ctx context.Context) ([]DeviceRecord, error) {
	var vms []DeviceRecord
	var vmErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		vms, vmErr = fetchAllPages(ctx, c, c.devicePager(virtualMachinesPath))
	}()
	devices, err := fetchAllPages(ctx, c, c.devicePager(devicesPath))
	wg.Wait()
	if err != nil {
		return nil, fmt.Errorf("fetch devices: %w", err)
	}
	if vmErr != nil {
		return nil, fmt.Errorf("fetch virtual machines: %w", vmErr)
	}
	return append(devices, vms...), nil
}

// devicePager returns the page fetcher for a device-shaped list endpoint
// (dcim devices or virtualization virtual machines).
func (c *Client) devicePager(apiPath string) pageFunc[DeviceRecord] {
	return func(ctx context.Context, offset, limit int) (int, []DeviceRecord, error) {
		q := url.Values{}
		q.Set("limit", fmt.Sprint(limit))
		q.Set("offset", fmt.Sprint(offset))
		// Only the fields deviceItem parses. NetBox ignores unknown names
		// (oob_ip on VMs), so devices and VMs share the list.
		q.Set("fields", "id,name,status,primary_ip4,oob_ip")
		// fields= alone only trims the response: NetBox <= 4.6 still runs
		// the per-row config-context subquery, which made late pages of a
		// fleet-sized sweep take 12-15s on the read replica. exclude= is
		// what drops the annotation from the queryset.
		q.Set("exclude", "config_context")

		var resp deviceListResponse
		if err := c.getPage(ctx, apiPath, q, &resp); err != nil {
			return 0, nil, err
		}
		records := make([]DeviceRecord, 0, len(resp.Results))
		for _, d := range resp.Results {
			records = append(records, d.toRecord())
		}
		return resp.Count, records, nil
	}
}
