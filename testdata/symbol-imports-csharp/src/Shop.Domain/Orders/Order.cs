using Shop.Domain.Auditing;
using Shop.Domain.Customers;

namespace Shop.Domain.Orders;

[Audited]
public partial class Order(Customer customer)
{
    private readonly List<OrderLine> _lines = [];

    public Guid Id { get; } = Guid.NewGuid();
    public Customer Customer { get; } = customer; // property named like its type
    public OrderStatus Status { get; private set; } = OrderStatus.Draft;
    public IReadOnlyList<OrderLine> Lines => _lines;

    public void Add(OrderLine line) => _lines.Add(line);
}
