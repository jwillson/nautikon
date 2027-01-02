# Tinkerbell runs this in a container on a machine without a system. Whatever it prints gets into logs, and the user
# data has keys of the cluster.
set -eu -o pipefail

disk=$(grep -lxs system /sys/block/*/serial | cut -d/ -f4) || true
if [ -z "$disk" ] || [ ! -e "/dev/$disk" ]; then
	echo "There is no disk called system, or more than one" >&2
	exit 1
fi
disk=/dev/$disk

fetch() {
	rm -f /sum && mkfifo /sum && { sha256sum </sum >/got & } &&
		wget -q -O - -T 60 "$IMAGE" | tee /sum | gunzip | dd of="$disk" bs=1M conv=fsync &&
		wait $! && grep -q "^$SHA256 " /got
}
tries=5
until fetch; do
	tries=$((tries - 1))
	if [ $tries = 0 ]; then
		echo "The image didn't arrive as it has to be: $IMAGE" >&2
		exit 1
	fi
	sleep 10
done

# For a moment, something else can have the disk open.
timeout 60 sh -c 'until blockdev --rereadpt "$0" && [ -e "${0}1" ]; do sleep 1; done' "$disk"
mount -t ext4 "${disk}1" /mnt
seed=/mnt/var/lib/cloud/seed/nocloud
umask 077
mkdir -p "$seed"
printf %s "$USER_DATA" >"$seed/user-data"
printf %s "$META_DATA" >"$seed/meta-data"
printf %s "$NETWORK" >"$seed/network-config"
umount /mnt
sync "$disk"
